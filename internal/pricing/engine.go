// Package pricing implements the Cost Engine's pricing calculation logic.
//
// Architecture (Clean Architecture / Hexagonal):
//   - Engine: Core business logic, independent of infrastructure
//   - PriceStore: Port (interface) for price data access
//   - Calculator: Billing model-specific calculation strategies
//   - Selector: Price candidate selection logic (latest effective date)
//   - Eligibility: Resource type validation and filtering
//
// Supported billing models:
//
//  1. Hourly: VM/compute resources billed per hour
//     Formula: unit_price_per_hour × hours × quantity
//
//  2. Usage-based: Serverless resources billed per execution
//     Formula: (memory_gb × duration_sec × invocations × price_per_gb_second) +
//     (invocations × price_per_request)
//
// Price selection strategy (Phase B):
//   - Query all candidates matching filters (provider, region, service, instance_type)
//   - Select candidate with latest effective_date
//   - Fallback to other strategies if no match (TBD)
//
// Usage:
//
//	engine := NewEngine(databaseStore)
//	input := Input{Items: []Item{
//	    {Service: "compute", BillingModel: "hourly", Provider: "aws",
//	     Region: "us-east-1", InstanceType: ptr("t3.medium"), Hours: ptr(730.0), Quantity: 2},
//	}}
//	response, err := engine.Calculate(ctx, input)
//	// response.TotalCost = sum of all items
//	// response.Breakdown[0].TotalCost = cost for first item
package pricing

import (
	"context"
	"fmt"

	"github.com/cost-engine/cost-engine/internal/errors"
)

// Input represents a pricing estimation request with multiple billable items.
// Follows clean architecture: domain model independent of HTTP/API layer.
type Input struct {
	Items []Item // One or more billable resources to price
}

// Item is a single billable resource with all necessary pricing parameters.
// Fields are pointers to distinguish between "not provided" (nil) and "zero value" (e.g., 0 hours).
type Item struct {
	ID                  string   // Client-provided identifier for tracking in response
	Service             string   // "compute" | "serverless" | "database" | "storage"
	BillingModel        string   // "hourly" | "usage-based"
	Provider            string   // "aws" | "gcp" | "azure"
	Region              string   // Cloud region (e.g., "us-east-1")
	InstanceType        *string  // Required for compute: "t3.medium", "Standard_D2s_v3", etc.
	Hours               *float64 // Required for hourly: usage hours (730 = full month)
	MemoryMB            *int64   // Required for serverless: function memory allocation
	AvgDurationMs       *int64   // Required for serverless: average execution duration
	InvocationsPerMonth *int64   // Required for serverless: monthly invocation count
}

// Response represents the pricing calculation response with detailed breakdown.
type Response struct {
	Breakdown []ItemBreakdown // One breakdown per input item (preserves order)
	TotalCost float64         // Sum of all item costs in USD
}

// ItemBreakdown is the detailed cost breakdown for a single item.
// Includes both raw pricing data and calculated costs.
type ItemBreakdown struct {
	ItemID           string         // Matches Item.ID from request
	Service          string         // Service category
	BillingModel     string         // Billing model used
	Provider         string         // Cloud provider
	Region           string         // Cloud region
	HourlyUnitPrice  *float64       // For hourly billing: price per hour (USD)
	Hours            *float64       // For hourly billing: usage hours
	ComputeCost      float64        // For hourly billing: total compute cost
	GBSeconds        *float64       // For serverless: total GB-seconds consumed
	Invocations      *int64         // For serverless: total invocations
	PricePerGBSecond *float64       // For serverless: price per GB-second (USD)
	PricePerRequest  *float64       // For serverless: price per invocation (USD)
	GBSecondsCost    float64        // For serverless: GB-seconds cost
	RequestsCost     float64        // For serverless: invocations cost
	ServerlessCost   float64        // For serverless: total serverless cost
	TotalCost        float64        // Total cost for this item (USD)
	PricingDetails   map[string]any // Additional metadata (SKU, effective_date, errors, etc.)
}

// Engine is the pricing calculation engine with context support.
// Thread-safe: Multiple goroutines can call Calculate concurrently.
type Engine struct {
	priceStore PriceStore // Port for price data access (injected dependency)
}

// NewEngine creates a new context-aware pricing engine with injected price store.
// The price store can be a database, cache, or mock for testing.
func NewEngine(store PriceStore) *Engine {
	return &Engine{priceStore: store}
}

// Calculate calculates pricing for all items in the input with context support.
// This is the main entry point for pricing calculations.
//
// Behavior:
//   - Processes all items even if some fail (partial success)
//   - Failed items have error details in breakdown.PricingDetails["error"]
//   - Returns response with all breakdowns (check each for errors)
//   - TotalCost is sum of successful calculations only
//
// Returns error only for:
//   - Empty input (no items)
//   - Invalid input structure
//
// Context usage:
//   - Passed to price store for cancellation support
//   - Useful for request timeouts, graceful shutdown
func (e *Engine) Calculate(ctx context.Context, input Input) (*Response, error) {
	if len(input.Items) == 0 {
		return nil, errors.ErrInvalidInput("pricing input must contain at least one item")
	}

	response := &Response{
		Breakdown: make([]ItemBreakdown, 0, len(input.Items)),
	}

	var totalCost float64

	for _, item := range input.Items {
		breakdown, err := e.calculateItem(ctx, item)
		if err != nil {
			// Continue processing even if one item fails
			// but return error in breakdown details
			breakdown = &ItemBreakdown{
				ItemID:         item.ID,
				Service:        item.Service,
				BillingModel:   item.BillingModel,
				Provider:       item.Provider,
				Region:         item.Region,
				PricingDetails: map[string]any{"error": err.Error()},
			}
		}

		response.Breakdown = append(response.Breakdown, *breakdown)
		totalCost += breakdown.TotalCost
	}

	response.TotalCost = round(totalCost, 6)
	return response, nil
}

// calculateItem calculates cost for a single item.
func (e *Engine) calculateItem(ctx context.Context, item Item) (*ItemBreakdown, error) {
	breakdown := &ItemBreakdown{
		ItemID:         item.ID,
		Service:        item.Service,
		BillingModel:   item.BillingModel,
		Provider:       item.Provider,
		Region:         item.Region,
		PricingDetails: make(map[string]any),
	}

	var err error
	switch item.BillingModel {
	case "hourly":
		err = e.calculateHourly(ctx, item, breakdown)
	case "usage-based":
		err = e.calculateUsageBased(ctx, item, breakdown)
	default:
		err = errors.ErrInvalidInput(fmt.Sprintf("unsupported billing model: %s", item.BillingModel))
	}

	breakdown.TotalCost = round(breakdown.ComputeCost+breakdown.ServerlessCost, 6)
	return breakdown, err
}

// calculateHourly computes cost for hourly (compute) billing.
func (e *Engine) calculateHourly(_ context.Context, item Item, breakdown *ItemBreakdown) error {
	// Validate required fields
	if item.InstanceType == nil {
		return errors.ErrMissingField("instance_type")
	}
	if item.Hours == nil {
		return errors.ErrMissingField("hours")
	}

	// Validate numeric constraints
	if *item.Hours <= 0 {
		return errors.ErrInvalidRange("hours", 0, "∞").WithDetail("value", *item.Hours)
	}

	// Look up unit price from store
	price, err := e.priceStore.GetPrice(item.Provider, item.Service, "vm", "hourly", item.Region, *item.InstanceType)
	if err != nil {
		return errors.ErrDatabaseError("get_price", err)
	}
	if price == nil {
		return errors.ErrPriceNotFound(item.Provider, item.Region, *item.InstanceType)
	}

	// Explicit calculation
	hourlyPrice := price.UnitPrice
	hours := *item.Hours
	computeCost := hourlyPrice * hours

	breakdown.HourlyUnitPrice = &hourlyPrice
	breakdown.Hours = &hours
	breakdown.ComputeCost = round(computeCost, 6)
	breakdown.PricingDetails["unit_price_per_hour"] = hourlyPrice
	breakdown.PricingDetails["hours"] = hours
	breakdown.PricingDetails["sku"] = price.SKU

	return nil
}

// calculateUsageBased computes cost for usage-based (serverless) billing.
func (e *Engine) calculateUsageBased(_ context.Context, item Item, breakdown *ItemBreakdown) error {
	// Validate required fields
	if item.MemoryMB == nil {
		return errors.ErrMissingField("memory_mb")
	}
	if item.AvgDurationMs == nil {
		return errors.ErrMissingField("avg_duration_ms")
	}
	if item.InvocationsPerMonth == nil {
		return errors.ErrMissingField("invocations_per_month")
	}

	// Validate numeric constraints
	if *item.MemoryMB <= 0 {
		return errors.ErrInvalidRange("memory_mb", 1, "∞").WithDetail("value", *item.MemoryMB)
	}
	if *item.AvgDurationMs <= 0 {
		return errors.ErrInvalidRange("avg_duration_ms", 1, "∞").WithDetail("value", *item.AvgDurationMs)
	}
	if *item.InvocationsPerMonth <= 0 {
		return errors.ErrInvalidRange("invocations_per_month", 1, "∞").WithDetail("value", *item.InvocationsPerMonth)
	}

	memoryGB := float64(*item.MemoryMB) / 1024.0
	durationSeconds := float64(*item.AvgDurationMs) / 1000.0
	invocations := float64(*item.InvocationsPerMonth)

	// Calculate GB-seconds
	gbSeconds := memoryGB * durationSeconds * invocations

	// Look up pricing for GB-seconds
	priceGBSecond, err := e.priceStore.GetPrice(item.Provider, item.Service, "lambda", "usage-based", item.Region, "gb-second")
	if err != nil {
		return errors.ErrDatabaseError("get_price", err)
	}
	if priceGBSecond == nil {
		return errors.ErrPriceNotFound(item.Provider, item.Region, "gb-second")
	}

	// Look up pricing for invocations
	priceRequest, err := e.priceStore.GetPrice(item.Provider, item.Service, "lambda", "usage-based", item.Region, "request")
	if err != nil {
		return errors.ErrDatabaseError("get_price", err)
	}
	if priceRequest == nil {
		return errors.ErrPriceNotFound(item.Provider, item.Region, "request")
	}

	// Explicit calculations
	gbSecondsCost := gbSeconds * priceGBSecond.UnitPrice
	requestsCost := invocations * priceRequest.UnitPrice

	breakdown.GBSeconds = &gbSeconds
	breakdown.Invocations = item.InvocationsPerMonth
	breakdown.PricePerGBSecond = &priceGBSecond.UnitPrice
	breakdown.PricePerRequest = &priceRequest.UnitPrice
	breakdown.GBSecondsCost = round(gbSecondsCost, 6)
	breakdown.RequestsCost = round(requestsCost, 6)
	breakdown.ServerlessCost = round(gbSecondsCost+requestsCost, 6)

	breakdown.PricingDetails["memory_mb"] = *item.MemoryMB
	breakdown.PricingDetails["avg_duration_ms"] = *item.AvgDurationMs
	breakdown.PricingDetails["invocations_per_month"] = *item.InvocationsPerMonth
	breakdown.PricingDetails["gb_seconds"] = gbSeconds
	breakdown.PricingDetails["price_per_gb_second"] = priceGBSecond.UnitPrice
	breakdown.PricingDetails["price_per_request"] = priceRequest.UnitPrice
	breakdown.PricingDetails["gb_seconds_cost"] = breakdown.GBSecondsCost
	breakdown.PricingDetails["requests_cost"] = breakdown.RequestsCost

	return nil
}
