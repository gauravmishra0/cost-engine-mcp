package pricing

import "time"

// Provider identifies cloud providers
type Provider string

const (
	AWS   Provider = "aws"
	GCP   Provider = "gcp"
	Azure Provider = "azure"
)

// Service identifies cloud services
type Service string

const (
	Compute    Service = "compute"
	Serverless Service = "serverless"
)

// ResourceType identifies specific resource types
type ResourceType string

const (
	VM       ResourceType = "vm"
	Lambda   ResourceType = "lambda"
	Function ResourceType = "function"
)

// BillingModel defines how pricing is structured
type BillingModel string

const (
	Hourly    BillingModel = "hourly"
	UsageBased BillingModel = "usage-based"
)

// PricingInput represents a pricing estimation request.
// Supports mixed billing models in a single request.
type PricingInput struct {
	Items []PricingItem `json:"items"`
}

// PricingItem is a single billable item (VM or serverless function)
type PricingItem struct {
	ID              string       `json:"id"` // User-provided identifier for line item
	Service         Service      `json:"service"`
	BillingModel    BillingModel `json:"billing_model"`
	Provider        string       `json:"provider"`
	Region          string       `json:"region"`

	// Compute (hourly) fields
	InstanceType *string `json:"instance_type,omitempty"`
	Hours        *float64 `json:"hours,omitempty"`

	// Serverless (usage-based) fields
	MemoryMB        *int64   `json:"memory_mb,omitempty"`
	AvgDurationMs   *int64   `json:"avg_duration_ms,omitempty"`
	InvocationsPerMonth *int64 `json:"invocations_per_month,omitempty"`
}

// PricingResponse is the response from the pricing service.
type PricingResponse struct {
	PricingVersion string            `json:"pricing_version"` // YYYY-MM-DD
	Currency       string            `json:"currency"`
	Breakdown      []ItemCost        `json:"breakdown"`
	Totals         TotalsCost        `json:"totals"`
}

// ItemCost represents the cost for a single pricing item.
type ItemCost struct {
	ItemID           string                 `json:"item_id"`
	Service          string                 `json:"service"`
	BillingModel     string                 `json:"billing_model"`
	Provider         string                 `json:"provider"`
	Region           string                 `json:"region"`

	// For hourly compute
	HourlyUnitPrice  *float64               `json:"hourly_unit_price,omitempty"`
	Hours            *float64               `json:"hours,omitempty"`
	ComputeCost      float64                `json:"compute_cost"`

	// For usage-based serverless
	GBSeconds        *float64               `json:"gb_seconds,omitempty"`
	Invocations      *int64                 `json:"invocations,omitempty"`
	PricePerGBSecond *float64               `json:"price_per_gb_second,omitempty"`
	PricePerRequest  *float64               `json:"price_per_request,omitempty"`
	GBSecondsCost    float64                `json:"gb_seconds_cost"`
	RequestsCost     float64                `json:"requests_cost"`
	ServerlessCost   float64                `json:"serverless_cost"`

	// Shared
	TotalCost        float64                `json:"total_cost"`
	PricingDetails   map[string]any `json:"pricing_details,omitempty"` // Raw pricing metadata
}

// TotalsCost summarizes all costs.
type TotalsCost struct {
	TotalCost   float64 `json:"total_cost"`
	CurrencyCode string  `json:"currency_code"`
}

// NormalizedPrice is the canonical form stored in the database.
// IMMUTABLE: all prices are versioned and never updated in place.
type NormalizedPrice struct {
	Provider      string                 `json:"provider"`
	Service       string                 `json:"service"`
	ResourceType  string                 `json:"resource_type"`
	BillingModel  string                 `json:"billing_model"`
	Region        string                 `json:"region"`
	SKU           string                 `json:"sku"`
	Unit          string                 `json:"unit"` // "hour", "gb-second", "request", etc.
	UnitPrice     float64                `json:"unit_price"`
	Currency      string                 `json:"currency"`
	Attributes    map[string]any `json:"attributes"`
	VersionedAt   time.Time              `json:"versioned_at"`
}

// EstimationError represents a validation or lookup error during pricing.
type EstimationError struct {
	ItemID  string `json:"item_id"`
	Message string `json:"message"`
}
