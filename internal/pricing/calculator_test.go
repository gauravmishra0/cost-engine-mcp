package pricing

import (
	"testing"
)

// mockPriceStore is a simple in-memory price store for testing.
type mockPriceStore struct {
	prices map[string]*NormalizedPrice
}

func (m *mockPriceStore) GetPrice(provider, service, resourceType, billingModel, region, sku string) (*NormalizedPrice, error) {
	key := provider + ":" + service + ":" + resourceType + ":" + billingModel + ":" + region + ":" + sku
	return m.prices[key], nil
}

func TestCalculatorHourlyCompute(t *testing.T) {
	// Setup mock prices
	store := &mockPriceStore{
		prices: make(map[string]*NormalizedPrice),
	}

	// Add price for t3.medium in ap-south-1 (1000 hours/month example)
	store.prices["aws:compute:vm:hourly:ap-south-1:t3.medium"] = &NormalizedPrice{
		Provider:     "aws",
		Service:      "compute",
		ResourceType: "vm",
		BillingModel: "hourly",
		Region:       "ap-south-1",
		SKU:          "t3.medium",
		Unit:         "hour",
		UnitPrice:    0.0334, // USD per hour
		Currency:     "USD",
	}

	calc := NewCalculator(store)

	// Test case 1: Basic hourly pricing
	input := PricingInput{
		Items: []PricingItem{
			{
				ID:           "item-1",
				Service:      Compute,
				BillingModel: Hourly,
				Provider:     "aws",
				Region:       "ap-south-1",
				InstanceType: strPtr("t3.medium"),
				Hours:        floatPtr(720), // 1 month
			},
		},
	}

	response, err := calc.Estimate(input, "2024-01-15")
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	if response == nil {
		t.Fatal("Expected response, got nil")
	}

	if len(response.Breakdown) != 1 {
		t.Fatalf("Expected 1 item in breakdown, got %d", len(response.Breakdown))
	}

	cost := response.Breakdown[0]

	// Expected: 0.0334 * 720 ≈ 24.048
	// Allow small floating-point differences
	if cost.ComputeCost < 23 || cost.ComputeCost > 25 {
		t.Fatalf("Expected compute cost ~24.048, got %f", cost.ComputeCost)
	}

	if response.Totals.TotalCost < 23 || response.Totals.TotalCost > 25 {
		t.Fatalf("Expected total cost ~24.048, got %f", response.Totals.TotalCost)
	}
}

func TestCalculatorServerless(t *testing.T) {
	// Setup mock prices
	store := &mockPriceStore{
		prices: make(map[string]*NormalizedPrice),
	}

	// Add serverless pricing (GCP Cloud Functions example)
	store.prices["gcp:serverless:lambda:usage-based:asia-south1:gb-second"] = &NormalizedPrice{
		Provider:     "gcp",
		Service:      "serverless",
		ResourceType: "lambda",
		BillingModel: "usage-based",
		Region:       "asia-south1",
		SKU:          "gb-second",
		Unit:         "gb-second",
		UnitPrice:    0.0000041667, // USD per GB-second
		Currency:     "USD",
	}

	store.prices["gcp:serverless:lambda:usage-based:asia-south1:request"] = &NormalizedPrice{
		Provider:     "gcp",
		Service:      "serverless",
		ResourceType: "lambda",
		BillingModel: "usage-based",
		Region:       "asia-south1",
		SKU:          "request",
		Unit:         "request",
		UnitPrice:    0.0000004, // USD per request
		Currency:     "USD",
	}

	calc := NewCalculator(store)

	// Test case: Serverless with 512MB memory, 200ms avg duration, 1M invocations/month
	input := PricingInput{
		Items: []PricingItem{
			{
				ID:                  "item-1",
				Service:             Serverless,
				BillingModel:        UsageBased,
				Provider:            "gcp",
				Region:              "asia-south1",
				MemoryMB:            int64Ptr(512),
				AvgDurationMs:       int64Ptr(200),
				InvocationsPerMonth: int64Ptr(1000000),
			},
		},
	}

	response, err := calc.Estimate(input, "2024-01-15")
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	if response == nil {
		t.Fatal("Expected response, got nil")
	}

	if len(response.Breakdown) != 1 {
		t.Fatalf("Expected 1 item in breakdown, got %d", len(response.Breakdown))
	}

	cost := response.Breakdown[0]

	// Expected: (512/1024) * (200/1000) * 1000000 = 100,000 GB-seconds
	// GB-seconds cost: 100,000 * 0.0000041667 ≈ 0.41667
	// Requests cost: 1,000,000 * 0.0000004 = 0.4
	// Total ≈ 0.81667

	if cost.ServerlessCost < 0.8 || cost.ServerlessCost > 0.9 {
		t.Fatalf("Expected serverless cost ~0.81667, got %f", cost.ServerlessCost)
	}

	if response.Totals.TotalCost < 0.8 || response.Totals.TotalCost > 0.9 {
		t.Fatalf("Expected total cost ~0.81667, got %f", response.Totals.TotalCost)
	}
}

func TestCalculatorValidation(t *testing.T) {
	store := &mockPriceStore{prices: make(map[string]*NormalizedPrice)}
	calc := NewCalculator(store)

	tests := []struct {
		name           string
		input          PricingInput
		expectError    bool
		checkBreakdown func(t *testing.T, breakdown []ItemCost)
	}{
		{
			name:        "Empty items",
			input:       PricingInput{Items: []PricingItem{}},
			expectError: true,
		},
		{
			name: "Hourly missing hours",
			input: PricingInput{
				Items: []PricingItem{
					{
						ID:           "item-1",
						Service:      Compute,
						BillingModel: Hourly,
						Provider:     "aws",
						Region:       "ap-south-1",
						InstanceType: strPtr("t3.medium"),
						// Missing Hours
					},
				},
			},
			expectError: false, // Lenient: returns partial result
			checkBreakdown: func(t *testing.T, breakdown []ItemCost) {
				if len(breakdown) != 1 {
					t.Fatalf("Expected 1 item, got %d", len(breakdown))
				}
				// Check that error is in pricing_details
				if details, ok := breakdown[0].PricingDetails["error"]; !ok {
					t.Fatalf("Expected error in pricing_details, got %v", details)
				}
			},
		},
		{
			name: "Serverless missing memory",
			input: PricingInput{
				Items: []PricingItem{
					{
						ID:                  "item-1",
						Service:             Serverless,
						BillingModel:        UsageBased,
						Provider:            "gcp",
						Region:              "asia-south1",
						AvgDurationMs:       int64Ptr(200),
						InvocationsPerMonth: int64Ptr(1000000),
						// Missing MemoryMB
					},
				},
			},
			expectError: false,
			checkBreakdown: func(t *testing.T, breakdown []ItemCost) {
				if len(breakdown) != 1 {
					t.Fatalf("Expected 1 item, got %d", len(breakdown))
				}
				if _, ok := breakdown[0].PricingDetails["error"]; !ok {
					t.Fatalf("Expected error in pricing_details")
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := calc.Estimate(tt.input, "2024-01-15")
			if (err != nil) != tt.expectError {
				t.Fatalf("expectError=%v, got error=%v", tt.expectError, err)
			}
			if tt.checkBreakdown != nil && resp != nil {
				tt.checkBreakdown(t, resp.Breakdown)
			}
		})
	}
}

// Helper functions
func strPtr(s string) *string {
	return &s
}

func floatPtr(f float64) *float64 {
	return &f
}

func int64Ptr(i int64) *int64 {
	return &i
}
