// Package database defines the Cost Engine's data models and database schema.
// The schema is designed for:
//   - Immutable pricing snapshots (versioned, never mutated)
//   - Efficient cost resolution queries (indexed by provider, region, instance_type)
//   - Audit trail (all versions retained, state transitions logged)
//   - Service discovery (metadata about available services/regions)
package database

import (
	"database/sql"
	"fmt"
	"time"
)

// PricingVersion represents a complete snapshot of all pricing data at a specific point in time.
//
// Design principles:
//   - IMMUTABLE: Prices never updated in place, new version created instead
//   - VERSIONED: Each sync run creates new version with unique version_date
//   - AUDITABLE: All versions retained (active, failed, in_progress) for comparison
//   - STATE MACHINE: Strict transitions: in_progress → active OR in_progress → failed
//
// Status lifecycle:
//  1. in_progress: Version created, ingestion ongoing (can fail or be cancelled)
//  2. active: Ingestion completed successfully, version available for queries
//  3. failed: Ingestion failed, error_msg contains details (can be retried)
//
// Query behavior:
//   - Only "active" versions are used for cost resolution
//   - "in_progress" versions are invisible to cost queries
//   - "failed" versions retained for debugging, can be reset and retried
//
// Uniqueness constraint:
//   - version_date is UNIQUE (one snapshot per calendar day)
//   - Retrying a date resets the existing version to in_progress
type PricingVersion struct {
	ID           string    // UUID, auto-generated primary key
	Provider     string    // Cloud provider: "aws" | "gcp" | "azure" (enables independent versions per provider)
	VersionDate  time.Time // Calendar date (YYYY-MM-DD), unique per provider
	FetchedAt    time.Time // Timestamp when ingestion started
	IngestedRows *int64    // Total price records ingested (NULL during in_progress)
	Status       string    // "in_progress" | "active" | "failed"
	ErrorMsg     *string   // Error details if status = failed (NULL otherwise)
	CreatedAt    time.Time // Row creation timestamp
}

// Price is the fundamental unit: a single SKU at a single price point for a specific version.
//
// IMMUTABLE: Prices are never updated. To change pricing, create a new version.
//
// Design:
//   - Each price belongs to exactly one pricing_version_id (FK with CASCADE DELETE)
//   - provider + service + resource_type + region + instance_type = unique price lookup
//   - Attributes (JSONB) store provider-specific metadata flexibly
//   - All prices normalized to USD for consistent cost calculations
//
// Example prices:
//
//	AWS EC2 t3.medium in us-east-1: {provider:"aws", service:"compute", resource_type:"vm",
//	   region:"us-east-1", instance_type:"t3.medium", unit_price:0.0416, unit:"hour"}
//	GCP e2-medium in us-central1: {provider:"gcp", service:"compute", resource_type:"vm",
//	   region:"us-central1", instance_type:"e2-medium", unit_price:0.0335, unit:"hour"}
type Price struct {
	ID               string         // UUID, auto-generated primary key
	PricingVersionID string         // FK to pricing_versions.id (CASCADE DELETE)
	Provider         string         // "aws" | "gcp" | "azure"
	Service          string         // "compute" | "serverless" | "storage" | "network" | "database"
	ResourceType     string         // "vm" | "lambda" | "function" | "disk" | "db" | etc.
	BillingModel     string         // "hourly" | "usage-based" | "monthly"
	Region           string         // Cloud region (e.g., "us-east-1", "us-central1", "eastus")
	InstanceType     string         // Specific SKU (e.g., "t3.medium", "Standard_D2s_v3", "n1-standard-1")
	SKU              string         // Provider's internal SKU identifier
	Unit             string         // Pricing unit: "hour" | "gb-second" | "request" | "gb" | etc.
	UnitPrice        float64        // Price per unit in USD (precision: 10 decimal places)
	Currency         string         // Always "USD" for now (future: multi-currency support)
	Attributes       map[string]any // JSON attributes: OS, tier, disk type, etc. (stored as JSONB)
	CreatedAt        time.Time      // Row creation timestamp
}

// PriceFilter is used to query prices based on various criteria.
// All fields are optional; non-empty fields are ANDed together in WHERE clause.
type PriceFilter struct {
	Provider     string // Filter by cloud provider
	Service      string // Filter by service category
	ResourceType string // Filter by resource type
	BillingModel string // Filter by billing model
	Region       string // Filter by region
	InstanceType string // Filter by instance type (exact match)
	SKU          string // Filter by SKU (exact match)
}

// ServiceMetadata tracks available services, regions, and billing models per provider.
// Used for service discovery and validation.
//
// Purpose:
//   - Enables dynamic service discovery ("what services are available in AWS?")
//   - Validates user requests ("is service X available in region Y?")
//   - Powers UI dropdowns and autocomplete
//   - Cached for fast lookups without querying entire prices table
//
// Update frequency:
//   - Updated during each pricing sync run
//   - Reflects current state of ingested pricing data
type ServiceMetadata struct {
	ID           string    // UUID primary key
	Provider     string    // Cloud provider
	Service      string    // Service category
	ResourceType string    // Resource type
	BillingModel string    // Billing model
	Regions      []string  // Available regions (JSON array)
	LastUpdated  time.Time // Last sync timestamp
}

// CreateTableStatements returns SQL DDL to create the schema from scratch.
//
// Schema features:
//   - UUID primary keys (gen_random_uuid())
//   - Foreign key constraints with CASCADE DELETE
//   - Indexes optimized for cost resolution queries:
//   - provider + service (most selective first)
//   - region + resource_type (geographic queries)
//   - instance_type (SKU lookups)
//   - sku (exact match queries)
//   - JSONB column for flexible attributes (GIN index for fast queries)
//   - UNIQUE constraint on pricing_versions.version_date
//
// Idempotency:
//   - All CREATE statements use "IF NOT EXISTS"
//   - Safe to call multiple times (e.g., on every server start)
//   - Won't drop or modify existing data
func CreateTableStatements() []string {
	return []string{
		// pricing_versions table
		`CREATE TABLE IF NOT EXISTS pricing_versions (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			provider VARCHAR(50) NOT NULL,
			version_date DATE NOT NULL,
			fetched_at TIMESTAMP NOT NULL DEFAULT NOW(),
			ingested_rows BIGINT,
			status VARCHAR(50) NOT NULL DEFAULT 'in_progress',
			error_msg TEXT,
			created_at TIMESTAMP NOT NULL DEFAULT NOW(),
			CONSTRAINT pricing_versions_provider_date_unique UNIQUE (provider, version_date)
		);
		CREATE INDEX IF NOT EXISTS idx_pricing_versions_provider ON pricing_versions(provider);
		CREATE INDEX IF NOT EXISTS idx_pricing_versions_version_date ON pricing_versions(version_date DESC);
		CREATE INDEX IF NOT EXISTS idx_pricing_versions_status ON pricing_versions(status);`,

		// prices table
		`CREATE TABLE IF NOT EXISTS prices (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			pricing_version_id UUID NOT NULL REFERENCES pricing_versions(id) ON DELETE CASCADE,
			provider VARCHAR(50) NOT NULL,
			service VARCHAR(100) NOT NULL,
			resource_type VARCHAR(100) NOT NULL,
			billing_model VARCHAR(50) NOT NULL,
			region VARCHAR(100) NOT NULL,
			instance_type VARCHAR(255) NOT NULL,
			sku VARCHAR(255) NOT NULL,
			unit VARCHAR(100) NOT NULL,
			unit_price NUMERIC(18, 10) NOT NULL,
			currency VARCHAR(10) NOT NULL DEFAULT 'USD',
			attributes JSONB,
			created_at TIMESTAMP NOT NULL DEFAULT NOW()
		);
		CREATE INDEX IF NOT EXISTS idx_prices_version_id ON prices(pricing_version_id);
		CREATE INDEX IF NOT EXISTS idx_prices_provider_service ON prices(provider, service);
		CREATE INDEX IF NOT EXISTS idx_prices_region_resource ON prices(region, resource_type);
		CREATE INDEX IF NOT EXISTS idx_prices_instance_type ON prices(instance_type);
		CREATE INDEX IF NOT EXISTS idx_prices_billing_model ON prices(billing_model);
		CREATE INDEX IF NOT EXISTS idx_prices_sku ON prices(sku);`,

		// service_metadata table
		`CREATE TABLE IF NOT EXISTS service_metadata (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			provider VARCHAR(50) NOT NULL,
			service VARCHAR(100) NOT NULL,
			resource_type VARCHAR(100) NOT NULL,
			billing_model VARCHAR(50) NOT NULL,
			regions TEXT[] NOT NULL,
			last_updated TIMESTAMP NOT NULL DEFAULT NOW(),
			UNIQUE(provider, service, resource_type, billing_model)
		);
		CREATE INDEX IF NOT EXISTS idx_service_metadata_provider ON service_metadata(provider);`,
	}
}

// InitializeDB creates all tables if they don't exist.
func InitializeDB(db *sql.DB) error {
	for _, stmt := range CreateTableStatements() {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("failed to create table: %w", err)
		}
	}
	return nil
}
