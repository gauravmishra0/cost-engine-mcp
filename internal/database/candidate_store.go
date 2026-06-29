package database

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cost-engine/cost-engine/internal/pricing"
)

// StorePriceCandidates stores price candidates from Phase A ingestion.
// Each candidate is stored as a Price record with attributes including effective_date.
func (r *Repository) StorePriceCandidates(ctx context.Context, versionID string, candidates []pricing.PriceCandidate) error {
	if len(candidates) == 0 {
		return nil
	}

	// Convert candidates to Price records
	prices := make([]Price, len(candidates))
	for i, c := range candidates {
		// Build attributes including effective_date for Phase B selection
		attrs := make(map[string]any)
		for k, v := range c.SourceAttributes {
			attrs[k] = v
		}
		attrs["effective_date"] = c.EffectiveDate.Format(time.RFC3339)
		attrs["source_sku"] = c.SourceSKU
		attrs["os"] = c.OS

		prices[i] = Price{
			PricingVersionID: versionID,
			Provider:         c.Provider,
			Service:          c.Service,
			ResourceType:     c.ResourceType,
			BillingModel:     c.BillingModel,
			Region:           c.Region,
			InstanceType:     c.InstanceType,
			SKU:              c.SourceSKU,
			Unit:             c.Unit,
			UnitPrice:        c.UnitPrice,
			Currency:         c.Currency,
			Attributes:       attrs,
		}
	}

	// Use existing InsertPrices method with batching
	batchSize := 2000
	for i := 0; i < len(prices); i += batchSize {
		end := i + batchSize
		if end > len(prices) {
			end = len(prices)
		}

		if err := r.InsertPrices(ctx, versionID, prices[i:end]); err != nil {
			return fmt.Errorf("failed to insert price batch: %w", err)
		}
	}

	return nil
}

// GetPriceCandidatesByKey retrieves all price candidates matching a canonical key.
// Used by Phase B selection logic.
func (r *Repository) GetPriceCandidatesByKey(ctx context.Context, key pricing.CanonicalKey) ([]pricing.PriceCandidate, error) {
	// Get latest active version scoped to the requested provider.
	// Each cloud provider has its own independent version history — using the
	// global latest would return the wrong version when providers sync on different days.
	version, err := r.GetLatestPricingVersionByProvider(ctx, key.Provider)
	if err != nil {
		return nil, fmt.Errorf("failed to get latest version: %w", err)
	}
	if version == nil {
		return nil, fmt.Errorf("no active pricing version found")
	}

	// Query prices matching the canonical key.
	// OS is stored in the attributes JSONB column because the prices table schema
	// predates multi-OS support; LOWER() ensures case-insensitive match
	// (AWS stores "Linux", all other paths store "linux").
	query := `
		SELECT 
			instance_type, unit, unit_price, currency, attributes
		FROM prices
		WHERE pricing_version_id = $1
			AND provider = $2
			AND region = $3
			AND service = $4
			AND resource_type = $5
			AND instance_type = $6
			AND billing_model = $7
			AND LOWER(attributes->>'os') = LOWER($8)
	`

	rows, err := r.db.QueryContext(ctx, query,
		version.ID,
		key.Provider,
		key.Region,
		key.Service,
		key.ResourceType,
		key.InstanceType,
		key.BillingModel,
		key.OS,
	)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}
	defer rows.Close()

	var candidates []pricing.PriceCandidate
	for rows.Next() {
		var (
			instanceType string
			unit         string
			unitPrice    float64
			currency     string
			attrsJSON    []byte
		)

		if err := rows.Scan(&instanceType, &unit, &unitPrice, &currency, &attrsJSON); err != nil {
			return nil, fmt.Errorf("scan failed: %w", err)
		}

		// Parse attributes
		var attrs map[string]any
		if err := json.Unmarshal(attrsJSON, &attrs); err != nil {
			return nil, fmt.Errorf("failed to parse attributes: %w", err)
		}

		// Extract effective_date from attributes
		effectiveDateStr, ok := attrs["effective_date"].(string)
		if !ok {
			continue // Skip if no effective_date
		}

		effectiveDate, err := time.Parse(time.RFC3339, effectiveDateStr)
		if err != nil {
			continue // Skip if invalid date
		}

		// Extract source_sku
		sourceSKU, _ := attrs["source_sku"].(string)

		// OS is already enforced by the SQL LOWER(attributes->>'os') filter,
		// so we can safely take it from the canonical key directly.

		candidate := pricing.PriceCandidate{
			CanonicalKey:     key,
			UnitPrice:        unitPrice,
			Unit:             unit,
			EffectiveDate:    effectiveDate,
			Currency:         currency,
			SourceAttributes: attrs,
			SourceSKU:        sourceSKU,
		}

		candidates = append(candidates, candidate)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows iteration failed: %w", err)
	}

	return candidates, nil
}

// GetPriceCandidatesAnyOS retrieves all price candidates matching a canonical key,
// but WITHOUT filtering by OS. Used for container/Fargate pricing where OS is not
// a differentiator and may be stored as NULL or empty string in the DB.
func (r *Repository) GetPriceCandidatesAnyOS(ctx context.Context, key pricing.CanonicalKey) ([]pricing.PriceCandidate, error) {
	version, err := r.GetLatestPricingVersionByProvider(ctx, key.Provider)
	if err != nil {
		return nil, fmt.Errorf("failed to get latest version: %w", err)
	}
	if version == nil {
		return nil, fmt.Errorf("no active pricing version found")
	}

	query := `
		SELECT
			instance_type, unit, unit_price, currency, attributes
		FROM prices
		WHERE pricing_version_id = $1
			AND provider = $2
			AND region = $3
			AND service = $4
			AND resource_type = $5
			AND instance_type = $6
			AND billing_model = $7
	`

	rows, err := r.db.QueryContext(ctx, query,
		version.ID,
		key.Provider,
		key.Region,
		key.Service,
		key.ResourceType,
		key.InstanceType,
		key.BillingModel,
	)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}
	defer rows.Close()

	var candidates []pricing.PriceCandidate
	for rows.Next() {
		var (
			instanceType string
			unit         string
			unitPrice    float64
			currency     string
			attrsJSON    []byte
		)

		if err := rows.Scan(&instanceType, &unit, &unitPrice, &currency, &attrsJSON); err != nil {
			return nil, fmt.Errorf("scan failed: %w", err)
		}

		var attrs map[string]any
		if err := json.Unmarshal(attrsJSON, &attrs); err != nil {
			return nil, fmt.Errorf("failed to parse attributes: %w", err)
		}

		effectiveDateStr, ok := attrs["effective_date"].(string)
		if !ok {
			continue
		}
		effectiveDate, err := time.Parse(time.RFC3339, effectiveDateStr)
		if err != nil {
			continue
		}

		sourceSKU, _ := attrs["source_sku"].(string)
		candidate := pricing.PriceCandidate{
			CanonicalKey:     key,
			UnitPrice:        unitPrice,
			Unit:             unit,
			EffectiveDate:    effectiveDate,
			Currency:         currency,
			SourceAttributes: attrs,
			SourceSKU:        sourceSKU,
		}
		candidates = append(candidates, candidate)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows iteration failed: %w", err)
	}

	return candidates, nil
}

// GetPriceCandidatesByInstanceTypeOnly retrieves candidates matching (provider, region,
// instance_type, billing_model) WITHOUT requiring an exact (service, resource_type) match.
// Used as a fallback in resolve-direct when the precise service/resource_type key is unknown
// (e.g. Azure non-VM services stored under "other/other", GCP generic services).
func (r *Repository) GetPriceCandidatesByInstanceTypeOnly(ctx context.Context, provider, region, instanceType, billingModel, os string) ([]pricing.PriceCandidate, error) {
	version, err := r.GetLatestPricingVersionByProvider(ctx, provider)
	if err != nil {
		return nil, fmt.Errorf("failed to get latest version: %w", err)
	}
	if version == nil {
		return nil, fmt.Errorf("no active pricing version found")
	}

	// OS filter: accept matching OS, empty OS, or NULL OS (non-compute services often omit it).
	query := `
		SELECT
			instance_type, unit, unit_price, currency, attributes, service, resource_type
		FROM prices
		WHERE pricing_version_id = $1
			AND provider = $2
			AND region = $3
			AND instance_type = $4
			AND billing_model = $5
			AND (
				attributes->>'os' IS NULL
				OR attributes->>'os' = ''
				OR LOWER(attributes->>'os') = LOWER($6)
			)
	`

	rows, err := r.db.QueryContext(ctx, query,
		version.ID, provider, region, instanceType, billingModel, os,
	)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}
	defer rows.Close()

	var candidates []pricing.PriceCandidate
	for rows.Next() {
		var (
			it           string
			unit         string
			unitPrice    float64
			currency     string
			attrsJSON    []byte
			svc          string
			rsrcType     string
		)
		if err := rows.Scan(&it, &unit, &unitPrice, &currency, &attrsJSON, &svc, &rsrcType); err != nil {
			return nil, fmt.Errorf("scan failed: %w", err)
		}
		var attrs map[string]any
		if err := json.Unmarshal(attrsJSON, &attrs); err != nil {
			return nil, fmt.Errorf("failed to parse attributes: %w", err)
		}
		effectiveDateStr, ok := attrs["effective_date"].(string)
		if !ok {
			continue
		}
		effectiveDate, err := time.Parse(time.RFC3339, effectiveDateStr)
		if err != nil {
			continue
		}
		sourceSKU, _ := attrs["source_sku"].(string)
		candidate := pricing.PriceCandidate{
			CanonicalKey: pricing.CanonicalKey{
				Provider:     provider,
				Region:       region,
				Service:      svc,
				ResourceType: rsrcType,
				InstanceType: instanceType,
				BillingModel: billingModel,
				OS:           os,
			},
			UnitPrice:        unitPrice,
			Unit:             unit,
			EffectiveDate:    effectiveDate,
			Currency:         currency,
			SourceAttributes: attrs,
			SourceSKU:        sourceSKU,
		}
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows iteration failed: %w", err)
	}
	return candidates, nil
}

// PriceCandidateStore implements pricing.PriceCandidateStore interface.
type PriceCandidateStore struct {
	repo *Repository
}

// NewPriceCandidateStore creates a new price candidate store.
func NewPriceCandidateStore(repo *Repository) *PriceCandidateStore {
	return &PriceCandidateStore{repo: repo}
}

// GetCandidates implements pricing.PriceCandidateStore interface.
func (s *PriceCandidateStore) GetCandidates(ctx context.Context, key pricing.CanonicalKey) ([]pricing.PriceCandidate, error) {
	return s.repo.GetPriceCandidatesByKey(ctx, key)
}
