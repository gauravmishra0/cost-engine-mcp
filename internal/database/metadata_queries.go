package database

import (
	"context"
	"fmt"
)

// GetPricingVersions returns the latest pricing versions.
func (r *Repository) GetPricingVersions(ctx context.Context, limit int) ([]PricingVersion, error) {
	query := `SELECT id, provider, version_date, fetched_at, ingested_rows, status, error_msg, created_at
		FROM pricing_versions
		ORDER BY version_date DESC, created_at DESC
		LIMIT $1`

	rows, err := r.db.QueryContext(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to query pricing versions: %w", err)
	}
	defer rows.Close()

	var versions []PricingVersion
	for rows.Next() {
		var v PricingVersion
		err := rows.Scan(&v.ID, &v.Provider, &v.VersionDate, &v.FetchedAt, &v.IngestedRows, &v.Status, &v.ErrorMsg, &v.CreatedAt)
		if err != nil {
			return nil, fmt.Errorf("failed to scan pricing version: %w", err)
		}
		versions = append(versions, v)
	}
	return versions, nil
}

// GetDistinctRegions returns available regions for a provider from the latest active pricing version.
func (r *Repository) GetDistinctRegions(ctx context.Context, provider string) ([]string, error) {
	// Use provider-scoped version to avoid cross-provider version collisions.
	latestVersion, err := r.GetLatestPricingVersionByProvider(ctx, provider)
	if err != nil {
		return nil, err
	}
	if latestVersion == nil {
		return []string{}, nil
	}

	query := `SELECT DISTINCT region FROM prices 
		WHERE pricing_version_id = $1 AND provider = $2
		ORDER BY region`

	rows, err := r.db.QueryContext(ctx, query, latestVersion.ID, provider)
	if err != nil {
		return nil, fmt.Errorf("failed to query regions: %w", err)
	}
	defer rows.Close()

	var regions []string
	for rows.Next() {
		var region string
		if err := rows.Scan(&region); err != nil {
			return nil, err
		}
		regions = append(regions, region)
	}
	return regions, nil
}

// GetDistinctServices returns available services for a provider (and optional region) from latest version.
func (r *Repository) GetDistinctServices(ctx context.Context, provider string, region string) ([]string, error) {
	latestVersion, err := r.GetLatestPricingVersionByProvider(ctx, provider)
	if err != nil {
		return nil, err
	}
	if latestVersion == nil {
		return []string{}, nil
	}

	query := `SELECT DISTINCT service FROM prices 
		WHERE pricing_version_id = $1 AND provider = $2`
	args := []interface{}{latestVersion.ID, provider}

	if region != "" {
		query += ` AND region = $3`
		args = append(args, region)
	}
	query += ` ORDER BY service`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query services: %w", err)
	}
	defer rows.Close()

	var services []string
	for rows.Next() {
		var service string
		if err := rows.Scan(&service); err != nil {
			return nil, err
		}
		services = append(services, service)
	}
	return services, nil
}

// GetDistinctResourceTypes returns available resource types for a provider/service.
func (r *Repository) GetDistinctResourceTypes(ctx context.Context, provider, service string) ([]string, error) {
	latestVersion, err := r.GetLatestPricingVersionByProvider(ctx, provider)
	if err != nil {
		return nil, err
	}
	if latestVersion == nil {
		return []string{}, nil
	}

	query := `SELECT DISTINCT resource_type FROM prices 
		WHERE pricing_version_id = $1 AND provider = $2 AND service = $3
		ORDER BY resource_type`

	rows, err := r.db.QueryContext(ctx, query, latestVersion.ID, provider, service)
	if err != nil {
		return nil, fmt.Errorf("failed to query resource types: %w", err)
	}
	defer rows.Close()

	var types []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		types = append(types, t)
	}
	return types, nil
}
