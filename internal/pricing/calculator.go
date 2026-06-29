package pricing

import (
	"fmt"
	"math"
)

// Calculator performs deterministic, explainable pricing calculations.
// All calculations are explicit: no defaults, no guesses, no approximations.
type Calculator struct {
	priceStore PriceStore
}

// PriceStore interface abstracts price lookup from the calculator.
type PriceStore interface {
	GetPrice(provider, service, resourceType, billingModel, region, sku string) (*NormalizedPrice, error)
}

// NewCalculator creates a new pricing calculator.
func NewCalculator(store PriceStore) *Calculator {
	return &Calculator{priceStore: store}
}

// Estimate processes a pricing request and returns a detailed response.
// The response includes full breakdown and explicit calculation details.
func (c *Calculator) Estimate(input PricingInput, pricingVersion string) (*PricingResponse, error) {
	if len(input.Items) == 0 {
		return nil, fmt.Errorf("pricing input must contain at least one item")
	}

	response := &PricingResponse{
		PricingVersion: pricingVersion,
		Currency:       "USD",
		Breakdown:      make([]ItemCost, 0, len(input.Items)),
	}

	var totalCost float64

	for _, item := range input.Items {
		cost, err := c.estimateItem(item)
		if err != nil {
			// Return validation error but continue processing
			cost = &ItemCost{
				ItemID: item.ID,
				Service: string(item.Service),
				BillingModel: string(item.BillingModel),
				Provider: item.Provider,
				Region: item.Region,
			}
			cost.PricingDetails = map[string]interface{}{
				"error": err.Error(),
			}
		}

		response.Breakdown = append(response.Breakdown, *cost)
		totalCost += cost.TotalCost
	}

	response.Totals = TotalsCost{
		TotalCost:    round(totalCost, 6),
		CurrencyCode: "USD",
	}

	return response, nil
}

// estimateItem calculates cost for a single item.
func (c *Calculator) estimateItem(item PricingItem) (*ItemCost, error) {
	cost := &ItemCost{
		ItemID:         item.ID,
		Service:        string(item.Service),
		BillingModel:   string(item.BillingModel),
		Provider:       item.Provider,
		Region:         item.Region,
		PricingDetails: make(map[string]interface{}),
	}

	// Route to appropriate calculator
	var err error
	switch item.BillingModel {
	case Hourly:
		err = c.calculateHourly(item, cost)
	case UsageBased:
		err = c.calculateUsageBased(item, cost)
	default:
		err = fmt.Errorf("unsupported billing model: %s", item.BillingModel)
	}

	cost.TotalCost = round(cost.ComputeCost+cost.ServerlessCost, 6)

	if err != nil {
		return cost, err
	}

	return cost, nil
}

// calculateHourly computes cost for hourly (compute) billing.
// Input: instance_type, hours
// Formula: cost = unit_price_per_hour × hours
func (c *Calculator) calculateHourly(item PricingItem, cost *ItemCost) error {
	// Validate required fields
	if item.InstanceType == nil {
		return fmt.Errorf("instance_type required for hourly billing")
	}
	if item.Hours == nil {
		return fmt.Errorf("hours required for hourly billing")
	}

	// Validate numeric constraints
	if *item.Hours <= 0 {
		return fmt.Errorf("hours must be positive, got %f", *item.Hours)
	}

	// Look up unit price from store
	price, err := c.priceStore.GetPrice(
		item.Provider,
		string(item.Service),
		string(VM),
		string(Hourly),
		item.Region,
		*item.InstanceType,
	)
	if err != nil {
		return fmt.Errorf("price lookup failed: %w", err)
	}
	if price == nil {
		return fmt.Errorf("no price found for %s %s in %s", item.Provider, *item.InstanceType, item.Region)
	}

	// Explicit calculation
	hourlyPrice := price.UnitPrice
	hours := *item.Hours
	computeCost := hourlyPrice * hours

	cost.HourlyUnitPrice = &hourlyPrice
	cost.Hours = &hours
	cost.ComputeCost = round(computeCost, 6)
	cost.PricingDetails["unit_price_per_hour"] = hourlyPrice
	cost.PricingDetails["hours"] = hours
	cost.PricingDetails["sku"] = price.SKU

	return nil
}

// calculateUsageBased computes cost for usage-based (serverless) billing.
// Input: memory_mb, avg_duration_ms, invocations_per_month
// Formula:
//   gb_seconds = (memory_mb / 1024) × (avg_duration_ms / 1000) × invocations
//   cost = (gb_seconds × price_per_gb_second) + (invocations × price_per_request)
func (c *Calculator) calculateUsageBased(item PricingItem, cost *ItemCost) error {
	// Validate required fields
	if item.MemoryMB == nil {
		return fmt.Errorf("memory_mb required for usage-based billing")
	}
	if item.AvgDurationMs == nil {
		return fmt.Errorf("avg_duration_ms required for usage-based billing")
	}
	if item.InvocationsPerMonth == nil {
		return fmt.Errorf("invocations_per_month required for usage-based billing")
	}

	// Validate numeric constraints
	if *item.MemoryMB <= 0 {
		return fmt.Errorf("memory_mb must be positive, got %d", *item.MemoryMB)
	}
	if *item.AvgDurationMs <= 0 {
		return fmt.Errorf("avg_duration_ms must be positive, got %d", *item.AvgDurationMs)
	}
	if *item.InvocationsPerMonth <= 0 {
		return fmt.Errorf("invocations_per_month must be positive, got %d", *item.InvocationsPerMonth)
	}

	memoryGB := float64(*item.MemoryMB) / 1024.0
	durationSeconds := float64(*item.AvgDurationMs) / 1000.0
	invocations := float64(*item.InvocationsPerMonth)

	// Calculate GB-seconds
	gbSeconds := memoryGB * durationSeconds * invocations

	// Look up pricing for GB-seconds
	priceGBSecond, err := c.priceStore.GetPrice(
		item.Provider,
		string(item.Service),
		string(Lambda),
		string(UsageBased),
		item.Region,
		"gb-second", // SKU for GB-second pricing
	)
	if err != nil {
		return fmt.Errorf("price lookup for gb-second failed: %w", err)
	}
	if priceGBSecond == nil {
		return fmt.Errorf("no gb-second price found for %s in %s", item.Provider, item.Region)
	}

	// Look up pricing for invocations
	priceRequest, err := c.priceStore.GetPrice(
		item.Provider,
		string(item.Service),
		string(Lambda),
		string(UsageBased),
		item.Region,
		"request", // SKU for request pricing
	)
	if err != nil {
		return fmt.Errorf("price lookup for request failed: %w", err)
	}
	if priceRequest == nil {
		return fmt.Errorf("no request price found for %s in %s", item.Provider, item.Region)
	}

	// Explicit calculations
	gbSecondsCost := gbSeconds * priceGBSecond.UnitPrice
	requestsCost := invocations * priceRequest.UnitPrice

	cost.GBSeconds = &gbSeconds
	cost.Invocations = item.InvocationsPerMonth
	cost.PricePerGBSecond = &priceGBSecond.UnitPrice
	cost.PricePerRequest = &priceRequest.UnitPrice
	cost.GBSecondsCost = round(gbSecondsCost, 6)
	cost.RequestsCost = round(requestsCost, 6)
	cost.ServerlessCost = round(gbSecondsCost+requestsCost, 6)

	cost.PricingDetails["memory_mb"] = *item.MemoryMB
	cost.PricingDetails["avg_duration_ms"] = *item.AvgDurationMs
	cost.PricingDetails["invocations_per_month"] = *item.InvocationsPerMonth
	cost.PricingDetails["gb_seconds"] = gbSeconds
	cost.PricingDetails["price_per_gb_second"] = priceGBSecond.UnitPrice
	cost.PricingDetails["price_per_request"] = priceRequest.UnitPrice
	cost.PricingDetails["gb_seconds_cost"] = cost.GBSecondsCost
	cost.PricingDetails["requests_cost"] = cost.RequestsCost

	return nil
}

// round rounds a float to n decimal places.
func round(val float64, decimals int) float64 {
	multiplier := math.Pow(10, float64(decimals))
	return math.Round(val*multiplier) / multiplier
}
