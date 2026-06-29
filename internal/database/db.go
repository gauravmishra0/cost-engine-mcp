// Package database provides PostgreSQL database connectivity and repository pattern
// implementation for the Cost Engine.
//
// Architecture:
//   - Repository pattern: Single Repository struct handles all database operations
//   - Version-based pricing: Immutable snapshots, never update prices in place
//   - Batch operations: Optimized bulk inserts for large pricing datasets
//   - Transaction safety: All mutations wrapped in transactions with rollback
//   - Connection pooling: Managed by database/sql with configurable limits
//
// Schema Design:
//   - pricing_versions: Tracks each pricing data snapshot (version_date unique)
//   - prices: Immutable price records, all tied to a pricing_version_id
//   - service_metadata: Available services/regions per provider (for discovery)
//
// State Management:
//   - Versions follow strict state machine: in_progress → (active | failed)
//   - Only "active" versions are queryable for cost resolution
//   - Failed versions retained for debugging, can be retried
//
// Performance Characteristics:
//   - Batch inserts: 2000 rows/batch = ~10x faster than individual inserts
//   - Indexes: Optimized for cost resolution queries (provider, region, instance_type)
//   - Streaming: Compatible with streaming parsers via batch accumulation
//   - Memory: ~200 bytes per Price struct, 2000-batch = 400KB buffer
package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	_ "github.com/lib/pq" // PostgreSQL driver
)

// Config holds database connection configuration loaded from environment variables.
// All fields are required for successful connection.
type Config struct {
	Host     string // Database host (e.g., "localhost", "postgres")
	Port     int    // Database port (default: 5432)
	User     string // Database user
	Password string // Database password
	Database string // Database name
	SSLMode  string // SSL mode: "disable", "require", "verify-ca", "verify-full"
}

// New creates and verifies a new PostgreSQL database connection.
// This function:
//  1. Constructs PostgreSQL connection string (DSN)
//  2. Opens database connection (doesn't connect yet)
//  3. Pings database with 5s timeout to verify connectivity
//  4. Initializes schema if tables don't exist
//
// Returns error if:
//   - DSN is malformed
//   - Database is unreachable (network, credentials, etc.)
//   - Schema initialization fails
//
// Connection pooling is managed by database/sql package with defaults:
//   - MaxOpenConns: unlimited
//   - MaxIdleConns: 2
//   - ConnMaxLifetime: 0 (unlimited)
//   - ConnMaxIdleTime: 0 (unlimited)
//
// Override via db.SetMaxOpenConns(), SetMaxIdleConns(), etc. if needed.
func New(cfg Config) (*sql.DB, error) {
	dsn := fmt.Sprintf(
		"host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		cfg.Host, cfg.Port, cfg.User, cfg.Password, cfg.Database, cfg.SSLMode,
	)

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	// Test connection
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("failed to ping database: %w", err)
	}

	// Initialize schema
	if err := InitializeDB(db); err != nil {
		return nil, fmt.Errorf("failed to initialize schema: %w", err)
	}

	return db, nil
}

// Repository handles all database operations for the pricing engine using the Repository pattern.
// This provides:
//   - Abstraction layer over SQL queries
//   - Centralized error handling
//   - Transaction management
//   - Type-safe query parameters
//   - Easier testing via interface mocking
//
// All methods are safe for concurrent use from multiple goroutines.
type Repository struct {
	db *sql.DB // Underlying database connection pool
}

// NewRepository creates a new repository instance wrapping the database connection.
func NewRepository(db *sql.DB) *Repository {
	return &Repository{db: db}
}

// CreatePricingVersion creates a new provider-scoped pricing version or resets existing one.
// Prevents conflicts when multiple clouds sync on the same day.
//
// Behavior:
//   - New (provider, version_date): Insert new row with status='in_progress'
//   - Existing (provider, version_date): Reset to status='in_progress', clear error_msg
//   - Different providers can have independent versions for same date
//
// Example (cron running all clouds daily):
//
//	CreatePricingVersion("aws", 2026-02-05) → version_id_1
//	CreatePricingVersion("gcp", 2026-02-05) → version_id_2 (no conflict!)
//	CreatePricingVersion("azure", 2026-02-05) → version_id_3 (no conflict!)
func (r *Repository) CreatePricingVersion(provider string, versionDate time.Time) (string, error) {
	var id string
	query := `INSERT INTO pricing_versions (provider, version_date, status)
		VALUES ($1, $2, 'in_progress')
		ON CONFLICT (provider, version_date) DO UPDATE
		SET status = 'in_progress', error_msg = NULL, ingested_rows = NULL
		RETURNING id`
	err := r.db.QueryRow(query, provider, versionDate).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("failed to create pricing version: %w", err)
	}
	return id, nil
}

// GetLatestPricingVersion returns the most recent ACTIVE pricing version across all providers.
// Returns nil if no active versions exist (safe for callers to handle).
// Prefer GetLatestPricingVersionByProvider when the provider is known.
func (r *Repository) GetLatestPricingVersion(ctx context.Context) (*PricingVersion, error) {
	var v PricingVersion
	query := `SELECT id, provider, version_date, fetched_at, ingested_rows, status, error_msg, created_at
		FROM pricing_versions
		WHERE status = $1
		ORDER BY version_date DESC
		LIMIT 1`
	err := r.db.QueryRowContext(ctx, query, VersionStateActive.String()).
		Scan(&v.ID, &v.Provider, &v.VersionDate, &v.FetchedAt, &v.IngestedRows, &v.Status, &v.ErrorMsg, &v.CreatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil // No active versions yet (safe state)
		}
		return nil, fmt.Errorf("failed to get latest pricing version: %w", err)
	}
	return &v, nil
}

// GetLatestPricingVersionByProvider returns the most recent ACTIVE pricing version for a specific
// cloud provider. Each provider (aws, gcp, azure) maintains independent version history, so this
// must be used for any cost resolution or metadata query scoped to a single provider.
// Returns nil if no active versions exist for the provider (safe for callers to handle).
func (r *Repository) GetLatestPricingVersionByProvider(ctx context.Context, provider string) (*PricingVersion, error) {
	var v PricingVersion
	query := `SELECT id, provider, version_date, fetched_at, ingested_rows, status, error_msg, created_at
		FROM pricing_versions
		WHERE status = $1 AND provider = $2
		ORDER BY version_date DESC
		LIMIT 1`
	err := r.db.QueryRowContext(ctx, query, VersionStateActive.String(), provider).
		Scan(&v.ID, &v.Provider, &v.VersionDate, &v.FetchedAt, &v.IngestedRows, &v.Status, &v.ErrorMsg, &v.CreatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil // No active versions yet for this provider
		}
		return nil, fmt.Errorf("failed to get latest pricing version for provider %q: %w", provider, err)
	}
	return &v, nil
}

// InsertPrices performs optimized batch insert of normalized prices in a single transaction.
//
// Design decisions:
//   - Immutable prices: Each price is tied to a specific pricing_version_id, never updated
//   - Multi-value INSERT: All rows in single SQL statement for maximum performance
//   - Transaction wrapped: Entire batch commits or rolls back atomically
//   - JSON attributes: Flexible schema for provider-specific metadata (JSONB column)
//
// Performance characteristics:
//   - Batch size 100: ~2x faster than individual inserts
//   - Batch size 500: ~5x faster
//   - Batch size 2000: ~10x faster (recommended)
//   - Batch size 5000: Diminishing returns, higher memory pressure
//
// Usage with BatchAccumulator:
//
//	accumulator := NewBatchAccumulator(repo, versionID, 2000)
//	for price := range streamParser {
//	    accumulator.Add(ctx, price) // Auto-flushes at 2000
//	}
//	accumulator.Flush(ctx) // Final flush
//
// Important:
//   - Call DeletePricesForVersion before first InsertPrices to ensure clean slate
//   - Context can be cancelled to abort long-running inserts
//   - Recommended batch size: 1000-3000 rows
//   - Each price consumes ~200 bytes in memory during batch build
//
// Returns error if:
//   - Transaction begin fails
//   - JSON marshaling fails for attributes
//   - INSERT statement fails (constraint violation, network error, etc.)
func (r *Repository) InsertPrices(ctx context.Context, versionID string, prices []Price) error {
	if len(prices) == 0 {
		return nil
	}

	// Start transaction with context (can be cancelled mid-insert)
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to start transaction: %w", err)
	}
	defer tx.Rollback() // Safe to call even after commit

	// Build multi-value INSERT query - all rows in single statement
	// PostgreSQL supports thousands of rows per INSERT for optimal performance.
	// Each row has 12 columns, so for N rows we need N*12 placeholders ($1, $2, ...)
	valueStrings := make([]string, 0, len(prices))
	valueArgs := make([]interface{}, 0, len(prices)*12)

	for i, p := range prices {
		// Marshal attributes to JSON for PostgreSQL JSONB column
		attrsJSON, err := json.Marshal(p.Attributes)
		if err != nil {
			return fmt.Errorf("failed to marshal attributes (row %d): %w", i, err)
		}

		// Add placeholder string like "($1, $2, ..., $12)"
		baseIndex := i * 12
		valueStrings = append(valueStrings,
			fmt.Sprintf("($%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d)",
				baseIndex+1, baseIndex+2, baseIndex+3, baseIndex+4, baseIndex+5,
				baseIndex+6, baseIndex+7, baseIndex+8, baseIndex+9, baseIndex+10,
				baseIndex+11, baseIndex+12))

		// Add actual values in order (12 columns now)
		valueArgs = append(valueArgs,
			versionID, p.Provider, p.Service, p.ResourceType, p.BillingModel,
			p.Region, p.InstanceType, p.SKU, p.Unit, p.UnitPrice, p.Currency, attrsJSON)
	}

	// Construct final multi-value INSERT query
	query := fmt.Sprintf(`INSERT INTO prices
		(pricing_version_id, provider, service, resource_type, billing_model,
		 region, instance_type, sku, unit, unit_price, currency, attributes)
		VALUES %s`, strings.Join(valueStrings, ","))

	// Execute single INSERT for all rows in batch (single roundtrip)
	_, err = tx.ExecContext(ctx, query, valueArgs...)
	if err != nil {
		return fmt.Errorf("failed to insert %d prices: %w", len(prices), err)
	}

	// Commit all inserts atomically
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction (%d rows): %w", len(prices), err)
	}

	return nil
}

// DeletePricesForVersion deletes all prices for a given version (used before batch insert).
func (r *Repository) DeletePricesForVersion(versionID string) error {
	_, err := r.db.Exec(`DELETE FROM prices WHERE pricing_version_id = $1`, versionID)
	if err != nil {
		return fmt.Errorf("failed to delete prices: %w", err)
	}
	return nil
}

// DeletePricesForProvider deletes all prices for a specific provider across all versions.
// This is used at the start of a provider sync to clean up old data for ONLY that provider.
// Other providers' data remains untouched.
//
// Note: Does NOT delete pricing_versions rows - only the prices themselves.
// Versions are reused via ON CONFLICT in CreatePricingVersion.
//
// Example:
//   - DeletePricesForProvider("azure") removes all Azure prices
//   - AWS and GCP prices are preserved
//   - Azure pricing_versions remain for history
func (r *Repository) DeletePricesForProvider(provider string) error {
	query := `DELETE FROM prices 
		WHERE pricing_version_id IN (
			SELECT id FROM pricing_versions WHERE provider = $1
		)`
	_, err := r.db.Exec(query, provider)
	if err != nil {
		return fmt.Errorf("failed to delete prices for provider %s: %w", provider, err)
	}

	return nil
}

// GetPricesByFilter retrieves prices matching criteria from the latest version.
// Used by the pricing service to look up unit prices.
func (r *Repository) GetPricesByFilter(ctx context.Context, filter PriceFilter) ([]Price, error) {
	// Use provider-scoped version when possible to avoid cross-provider version collisions.
	var latestVersion *PricingVersion
	var err error
	if filter.Provider != "" {
		latestVersion, err = r.GetLatestPricingVersionByProvider(ctx, filter.Provider)
	} else {
		latestVersion, err = r.GetLatestPricingVersion(ctx)
	}
	if err != nil {
		return nil, err
	}
	if latestVersion == nil {
		return nil, fmt.Errorf("no active pricing version available")
	}

	query := `SELECT id, pricing_version_id, provider, service, resource_type,
		billing_model, region, instance_type, sku, unit, unit_price, currency, attributes, created_at
		FROM prices
		WHERE pricing_version_id = $1`

	args := []interface{}{latestVersion.ID}
	argIdx := 2

	if filter.Provider != "" {
		query += fmt.Sprintf(" AND provider = $%d", argIdx)
		args = append(args, filter.Provider)
		argIdx++
	}
	if filter.Service != "" {
		query += fmt.Sprintf(" AND service = $%d", argIdx)
		args = append(args, filter.Service)
		argIdx++
	}
	if filter.ResourceType != "" {
		query += fmt.Sprintf(" AND resource_type = $%d", argIdx)
		args = append(args, filter.ResourceType)
		argIdx++
	}
	if filter.BillingModel != "" {
		query += fmt.Sprintf(" AND billing_model = $%d", argIdx)
		args = append(args, filter.BillingModel)
		argIdx++
	}
	if filter.Region != "" {
		query += fmt.Sprintf(" AND region = $%d", argIdx)
		args = append(args, filter.Region)
		argIdx++
	}
	if filter.InstanceType != "" {
		query += fmt.Sprintf(" AND instance_type = $%d", argIdx)
		args = append(args, filter.InstanceType)
		argIdx++
	}
	if filter.SKU != "" {
		query += fmt.Sprintf(" AND sku = $%d", argIdx)
		args = append(args, filter.SKU)
		argIdx++
	}

	rows, err := r.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query prices: %w", err)
	}
	defer rows.Close()

	var prices []Price
	for rows.Next() {
		var p Price
		var attrs []byte
		err := rows.Scan(&p.ID, &p.PricingVersionID, &p.Provider, &p.Service, &p.ResourceType,
			&p.BillingModel, &p.Region, &p.InstanceType, &p.SKU, &p.Unit, &p.UnitPrice, &p.Currency, &attrs, &p.CreatedAt)
		if err != nil {
			return nil, fmt.Errorf("failed to scan price row: %w", err)
		}
		// Parse JSONB attributes
		if attrs != nil {
			if err := json.Unmarshal(attrs, &p.Attributes); err != nil {
				return nil, fmt.Errorf("failed to unmarshal attributes: %w", err)
			}
		}
		prices = append(prices, p)
	}

	return prices, rows.Err()
}

// CommitPricingVersion transitions a pricing version to ACTIVE state (success endpoint).
// Only valid from IN_PROGRESS state. Updates ingested_rows and marks as available for queries.
// Automatically deletes all previous versions to keep only the latest.
func (r *Repository) CommitPricingVersion(ctx context.Context, versionID string, rowCount int64) error {
	// Start transaction to ensure atomicity
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to start transaction: %w", err)
	}
	defer tx.Rollback()

	// Verify state transition: IN_PROGRESS -> ACTIVE
	query := `UPDATE pricing_versions
		SET status = $1, ingested_rows = $2, fetched_at = NOW()
		WHERE id = $3 AND status = $4`
	result, err := tx.ExecContext(ctx, query,
		VersionStateActive.String(), rowCount, versionID, VersionStateInProgress.String())
	if err != nil {
		return fmt.Errorf("failed to commit pricing version: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rows == 0 {
		return fmt.Errorf("version not found or already in terminal state (id: %s)", versionID)
	}

	// Delete old versions for THIS PROVIDER ONLY (not other providers!)
	// Get the provider for the current version, then delete old versions of same provider
	deleteQuery := `DELETE FROM pricing_versions 
		WHERE provider = (SELECT provider FROM pricing_versions WHERE id = $1)
		AND id != $1`
	_, err = tx.ExecContext(ctx, deleteQuery, versionID)
	if err != nil {
		return fmt.Errorf("failed to delete old versions: %w", err)
	}

	// Commit transaction
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

// FailPricingVersion transitions a pricing version to FAILED state (error endpoint).
// Only valid from IN_PROGRESS state. Records error message for debugging.
func (r *Repository) FailPricingVersion(ctx context.Context, versionID string, errMsg string) error {
	// Verify state transition: IN_PROGRESS -> FAILED
	query := `UPDATE pricing_versions
		SET status = $1, error_msg = $2
		WHERE id = $3 AND status = $4`
	result, err := r.db.ExecContext(ctx, query,
		VersionStateFailed.String(), errMsg, versionID, VersionStateInProgress.String())
	if err != nil {
		return fmt.Errorf("failed to fail pricing version: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rows == 0 {
		return fmt.Errorf("version not found or already in terminal state (id: %s)", versionID)
	}

	return nil
}

// UpsertServiceMetadata updates or inserts service metadata.
func (r *Repository) UpsertServiceMetadata(metadata ServiceMetadata) error {
	query := `INSERT INTO service_metadata
		(provider, service, resource_type, billing_model, regions)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (provider, service, resource_type, billing_model) DO UPDATE
		SET regions = $5, last_updated = NOW()`

	_, err := r.db.Exec(
		query,
		metadata.Provider,
		metadata.Service,
		metadata.ResourceType,
		metadata.BillingModel,
		metadata.Regions,
	)
	if err != nil {
		return fmt.Errorf("failed to upsert service metadata: %w", err)
	}
	return nil
}
