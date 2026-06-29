package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/cost-engine/cost-engine/internal/database"
	"github.com/cost-engine/cost-engine/internal/pricing"
)

// PricingRepository implements PriceStore interface.
type PricingRepository struct {
	db *sql.DB
}

// New creates a new pricing repository.
func New(db *sql.DB) *PricingRepository {
	return &PricingRepository{db: db}
}

// GetPrice retrieves a price from the database.
// Returns nil if no price is found.
// Implements pricing.PriceStore interface (no context param).
func (r *PricingRepository) GetPrice(provider, service, resourceType, billingModel, region, sku string) (*pricing.NormalizedPrice, error) {
	// Get latest pricing version first
	var versionID string
	versionQuery := `
		SELECT id FROM pricing_versions
		WHERE status = 'active'
		ORDER BY version_date DESC
		LIMIT 1
	`
	err := r.db.QueryRow(versionQuery).Scan(&versionID)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get pricing version: %w", err)
	}

	// Query for the price
	query := `
		SELECT provider, service, resource_type, billing_model, region, sku, unit, unit_price, currency, attributes
		FROM prices
		WHERE pricing_version_id = $1
			AND provider = $2
			AND service = $3
			AND resource_type = $4
			AND billing_model = $5
			AND region = $6
			AND sku = $7
		LIMIT 1
	`

	var attrs []byte
	price := &pricing.NormalizedPrice{}

	err = r.db.QueryRow(query, versionID, provider, service, resourceType, billingModel, region, sku).
		Scan(&price.Provider, &price.Service, &price.ResourceType, &price.BillingModel,
			&price.Region, &price.SKU, &price.Unit, &price.UnitPrice, &price.Currency, &attrs)

	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil // Price not found
		}
		return nil, fmt.Errorf("failed to query price: %w", err)
	}

	// Parse JSONB attributes if present
	if attrs != nil {
		if err := json.Unmarshal(attrs, &price.Attributes); err != nil {
			return nil, fmt.Errorf("failed to unmarshal attributes: %w", err)
		}
	}

	return price, nil
}

// GetLatestPricingVersion retrieves the latest pricing version.
func (r *PricingRepository) GetLatestPricingVersion(ctx context.Context) (*database.PricingVersion, error) {
	query := `
		SELECT id, version_date, fetched_at, ingested_rows, status, error_msg, created_at
		FROM pricing_versions
		WHERE status = 'active'
		ORDER BY version_date DESC
		LIMIT 1
	`

	v := &database.PricingVersion{}
	err := r.db.QueryRowContext(ctx, query).Scan(
		&v.ID, &v.VersionDate, &v.FetchedAt, &v.IngestedRows, &v.Status, &v.ErrorMsg, &v.CreatedAt,
	)

	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get latest pricing version: %w", err)
	}

	return v, nil
}

// CreatePricingVersion creates a new pricing version.
func (r *PricingRepository) CreatePricingVersion(ctx context.Context, versionDate string) (string, error) {
	var id string
	query := `
		INSERT INTO pricing_versions (version_date, status)
		VALUES ($1, 'processing')
		RETURNING id
	`
	err := r.db.QueryRowContext(ctx, query, versionDate).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("failed to create pricing version: %w", err)
	}
	return id, nil
}

// CommitPricingVersion marks a pricing version as committed.
func (r *PricingRepository) CommitPricingVersion(ctx context.Context, versionID string, rowCount int64) error {
	query := `
		UPDATE pricing_versions
		SET status = 'committed', ingested_rows = $1, fetched_at = NOW()
		WHERE id = $2
	`
	_, err := r.db.ExecContext(ctx, query, rowCount, versionID)
	if err != nil {
		return fmt.Errorf("failed to commit pricing version: %w", err)
	}
	return nil
}

// FailPricingVersion marks a pricing version as failed.
func (r *PricingRepository) FailPricingVersion(ctx context.Context, versionID string, errMsg string) error {
	query := `
		UPDATE pricing_versions
		SET status = 'failed', error_msg = $1
		WHERE id = $2
	`
	_, err := r.db.ExecContext(ctx, query, errMsg, versionID)
	if err != nil {
		return fmt.Errorf("failed to fail pricing version: %w", err)
	}
	return nil
}

// InsertPrices batch inserts prices into the database.
func (r *PricingRepository) InsertPrices(ctx context.Context, versionID string, prices []database.Price) error {
	if len(prices) == 0 {
		return nil
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to start transaction: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO prices
		(pricing_version_id, provider, service, resource_type, billing_model, region, sku, unit, unit_price, currency, attributes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
	`)
	if err != nil {
		return fmt.Errorf("failed to prepare statement: %w", err)
	}
	defer stmt.Close()

	for _, p := range prices {
		attrsJSON, _ := json.Marshal(p.Attributes)
		_, err := stmt.ExecContext(ctx,
			versionID, p.Provider, p.Service, p.ResourceType, p.BillingModel,
			p.Region, p.SKU, p.Unit, p.UnitPrice, p.Currency, attrsJSON,
		)
		if err != nil {
			return fmt.Errorf("failed to insert price: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}
