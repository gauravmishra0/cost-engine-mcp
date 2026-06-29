package domain

import "time"

// Price represents a normalized pricing record.
type Price struct {
	ID               string
	PricingVersionID string
	Provider         string // aws, gcp, azure
	Service          string // compute, serverless
	ResourceType     string // vm, lambda, function
	BillingModel     string // hourly, usage-based
	Region           string
	SKU              string
	Unit             string // hour, gb-second, request
	UnitPrice        float64
	Currency         string // USD
	Attributes       map[string]any
	CreatedAt        time.Time
}

// PricingVersion represents a snapshot of pricing data.
type PricingVersion struct {
	ID           string
	VersionDate  time.Time
	FetchedAt    time.Time
	IngestedRows int64
	Status       string // pending, processing, committed, failed
	ErrorMsg     *string
	CreatedAt    time.Time
}

// VersionInfo contains metadata about the current pricing version.
type VersionInfo struct {
	Version      string    `json:"version"`
	FetchedAt    time.Time `json:"fetched_at"`
	IngestedRows int64     `json:"ingested_rows"`
	Status       string    `json:"status"`
}

// ServiceInfo contains information about available services.
type ServiceInfo struct {
	Services map[string][]string `json:"services"`
}

// RegionInfo contains information about available regions.
type RegionInfo struct {
	Regions []string `json:"regions"`
}
