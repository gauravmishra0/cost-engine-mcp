package pricing

import (
	"context"
	"testing"
	"time"
)

// =============================================================================
// PHASE B SELECTION TESTS
// =============================================================================
//
// These tests prove the selection rule:
//   - Select by LATEST effectiveDate
//   - NEVER by lowest price
//   - Deterministic resolution for ties
//
// =============================================================================

// -----------------------------------------------------------------------------
// NEGATIVE TEST: Cheaper but older prices are NOT selected
// -----------------------------------------------------------------------------
//
// This is the core test proving we don't pick by price.
//
// Scenario:
//   Two prices for same VM (Standard_D16s_v5):
//   - Price A: $1.504/hour, effectiveDate: 2024-01-01 (OLD)
//   - Price B: $1.600/hour, effectiveDate: 2024-06-01 (NEW, MORE EXPENSIVE)
//
// WRONG behavior: Select $1.504 because it's cheaper
// CORRECT behavior: Select $1.600 because it has latest effectiveDate
//
// -----------------------------------------------------------------------------

func TestSelectsLatestNotCheapest(t *testing.T) {
	store := NewInMemoryCandidateStore()
	selector := NewSelector(store)
	ctx := context.Background()

	key := CanonicalKey{
		Provider:     "azure",
		Region:       "eastus2",
		Service:      "compute",
		ResourceType: "vm",
		InstanceType: "Standard_D16s_v5",
		BillingModel: "hourly",
		OS:           "linux",
	}

	// Add OLD price (CHEAPER)
	store.Add(PriceCandidate{
		CanonicalKey:  key,
		UnitPrice:     1.504, // Cheaper
		EffectiveDate: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), // Older
		Unit:          "hour",
		Currency:      "USD",
	})

	// Add NEW price (MORE EXPENSIVE)
	store.Add(PriceCandidate{
		CanonicalKey:  key,
		UnitPrice:     1.600, // More expensive
		EffectiveDate: time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), // Newer
		Unit:          "hour",
		Currency:      "USD",
	})

	// Select
	selected, err := selector.Select(ctx, key)
	if err != nil {
		t.Fatalf("Select failed: %v", err)
	}
	if selected == nil {
		t.Fatal("Expected selected candidate, got nil")
	}

	// MUST select the MORE EXPENSIVE price because it has LATEST effectiveDate
	if selected.UnitPrice == 1.504 {
		t.Errorf("VIOLATION: Selected cheaper price $1.504 instead of latest price $1.600")
		t.Error("Selection must be by effectiveDate, NOT by price")
	}

	if selected.UnitPrice != 1.600 {
		t.Errorf("Expected UnitPrice=1.600 (latest), got %f", selected.UnitPrice)
	}

	expectedDate := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
	if !selected.EffectiveDate.Equal(expectedDate) {
		t.Errorf("Expected EffectiveDate=2024-06-01, got %s", selected.EffectiveDate)
	}

	t.Logf("✓ Correctly selected $%.3f (latest) over $1.504 (cheaper but older)", selected.UnitPrice)
}

// -----------------------------------------------------------------------------
// NEGATIVE TEST: Multiple candidates resolve deterministically
// -----------------------------------------------------------------------------
//
// When multiple candidates have the SAME effectiveDate, selection must be
// deterministic (same input → same output every time).
//
// Tiebreaker: highest price (conservative estimate, won't underestimate costs)
//
// -----------------------------------------------------------------------------

func TestDeterministicSelectionOnSameDate(t *testing.T) {
	store := NewInMemoryCandidateStore()
	selector := NewSelector(store)
	ctx := context.Background()

	key := CanonicalKey{
		Provider:     "aws",
		Region:       "us-east-1",
		Service:      "compute",
		ResourceType: "vm",
		InstanceType: "m5.xlarge",
		BillingModel: "hourly",
		OS:           "linux",
	}

	sameDate := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)

	// Add three candidates with SAME effectiveDate but different prices
	store.Add(PriceCandidate{
		CanonicalKey:  key,
		UnitPrice:     0.192,
		EffectiveDate: sameDate,
		Unit:          "hour",
		Currency:      "USD",
		SourceSKU:     "SKU-A",
	})

	store.Add(PriceCandidate{
		CanonicalKey:  key,
		UnitPrice:     0.200, // Highest
		EffectiveDate: sameDate,
		Unit:          "hour",
		Currency:      "USD",
		SourceSKU:     "SKU-B",
	})

	store.Add(PriceCandidate{
		CanonicalKey:  key,
		UnitPrice:     0.188, // Lowest
		EffectiveDate: sameDate,
		Unit:          "hour",
		Currency:      "USD",
		SourceSKU:     "SKU-C",
	})

	// Run selection multiple times - must always return same result
	var firstResult *PriceCandidate
	for i := 0; i < 10; i++ {
		selected, err := selector.Select(ctx, key)
		if err != nil {
			t.Fatalf("Select failed on iteration %d: %v", i, err)
		}
		if selected == nil {
			t.Fatalf("Expected selected candidate on iteration %d, got nil", i)
		}

		if firstResult == nil {
			firstResult = selected
		} else {
			// Must be deterministic
			if selected.UnitPrice != firstResult.UnitPrice {
				t.Errorf("VIOLATION: Non-deterministic selection")
				t.Errorf("  Iteration 0: $%f", firstResult.UnitPrice)
				t.Errorf("  Iteration %d: $%f", i, selected.UnitPrice)
			}
		}
	}

	// Tiebreaker should select HIGHEST price (conservative)
	if firstResult.UnitPrice != 0.200 {
		t.Errorf("Expected highest price $0.200 as tiebreaker, got $%f", firstResult.UnitPrice)
	}

	t.Logf("✓ Deterministic selection: always $%.3f (highest, conservative tiebreaker)", firstResult.UnitPrice)
}

// -----------------------------------------------------------------------------
// TEST: Single candidate returns that candidate
// -----------------------------------------------------------------------------

func TestSingleCandidateSelected(t *testing.T) {
	store := NewInMemoryCandidateStore()
	selector := NewSelector(store)
	ctx := context.Background()

	key := CanonicalKey{
		Provider:     "azure",
		Region:       "westeurope",
		Service:      "compute",
		ResourceType: "vm",
		InstanceType: "Standard_B2s",
		BillingModel: "hourly",
		OS:           "linux",
	}

	expected := PriceCandidate{
		CanonicalKey:  key,
		UnitPrice:     0.0416,
		EffectiveDate: time.Date(2024, 3, 15, 0, 0, 0, 0, time.UTC),
		Unit:          "hour",
		Currency:      "USD",
	}
	store.Add(expected)

	selected, err := selector.Select(ctx, key)
	if err != nil {
		t.Fatalf("Select failed: %v", err)
	}
	if selected == nil {
		t.Fatal("Expected selected candidate, got nil")
	}

	if selected.UnitPrice != expected.UnitPrice {
		t.Errorf("Expected UnitPrice=%f, got %f", expected.UnitPrice, selected.UnitPrice)
	}

	t.Logf("✓ Single candidate correctly selected: $%.4f", selected.UnitPrice)
}

// -----------------------------------------------------------------------------
// TEST: No candidates returns nil
// -----------------------------------------------------------------------------

func TestNoCandidatesReturnsNil(t *testing.T) {
	store := NewInMemoryCandidateStore()
	selector := NewSelector(store)
	ctx := context.Background()

	key := CanonicalKey{
		Provider:     "aws",
		Region:       "ap-south-1",
		Service:      "compute",
		ResourceType: "vm",
		InstanceType: "nonexistent.xlarge",
		BillingModel: "hourly",
		OS:           "linux",
	}

	selected, err := selector.Select(ctx, key)
	if err != nil {
		t.Fatalf("Select should not error on missing price: %v", err)
	}
	if selected != nil {
		t.Errorf("Expected nil for nonexistent price, got %+v", selected)
	}

	t.Log("✓ Correctly returns nil for nonexistent canonical key")
}

// -----------------------------------------------------------------------------
// TEST: Multiple date updates select most recent
// -----------------------------------------------------------------------------

func TestMultipleDateUpdatesSelectsMostRecent(t *testing.T) {
	store := NewInMemoryCandidateStore()
	selector := NewSelector(store)
	ctx := context.Background()

	key := CanonicalKey{
		Provider:     "aws",
		Region:       "eu-west-1",
		Service:      "compute",
		ResourceType: "vm",
		InstanceType: "c6i.2xlarge",
		BillingModel: "hourly",
		OS:           "linux",
	}

	// Simulate price history with multiple updates
	priceHistory := []struct {
		date  time.Time
		price float64
	}{
		{time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC), 0.340},  // Initial
		{time.Date(2023, 6, 1, 0, 0, 0, 0, time.UTC), 0.320},  // Price drop
		{time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), 0.336},  // Slight increase
		{time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), 0.328},  // Current (should be selected)
	}

	// Add in random order to prove selection doesn't depend on insertion order
	store.Add(PriceCandidate{CanonicalKey: key, UnitPrice: priceHistory[2].price, EffectiveDate: priceHistory[2].date, Unit: "hour", Currency: "USD"})
	store.Add(PriceCandidate{CanonicalKey: key, UnitPrice: priceHistory[0].price, EffectiveDate: priceHistory[0].date, Unit: "hour", Currency: "USD"})
	store.Add(PriceCandidate{CanonicalKey: key, UnitPrice: priceHistory[3].price, EffectiveDate: priceHistory[3].date, Unit: "hour", Currency: "USD"})
	store.Add(PriceCandidate{CanonicalKey: key, UnitPrice: priceHistory[1].price, EffectiveDate: priceHistory[1].date, Unit: "hour", Currency: "USD"})

	selected, err := selector.Select(ctx, key)
	if err != nil {
		t.Fatalf("Select failed: %v", err)
	}
	if selected == nil {
		t.Fatal("Expected selected candidate, got nil")
	}

	// Must select most recent (2024-06-01, $0.328)
	expectedDate := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
	if !selected.EffectiveDate.Equal(expectedDate) {
		t.Errorf("Expected EffectiveDate=2024-06-01, got %s", selected.EffectiveDate)
	}
	if selected.UnitPrice != 0.328 {
		t.Errorf("Expected UnitPrice=0.328 (most recent), got %f", selected.UnitPrice)
	}

	t.Logf("✓ Correctly selected most recent: $%.3f from %s", selected.UnitPrice, selected.EffectiveDate.Format("2006-01-02"))
}

// =============================================================================
// PIPELINE INTEGRATION TESTS
// =============================================================================

func TestPipelineAzureEndToEnd(t *testing.T) {
	pipeline := NewPipeline()
	ctx := context.Background()

	// Inject test time
	originalTime := currentTime
	currentTime = func() time.Time {
		return time.Date(2024, 6, 15, 12, 0, 0, 0, time.UTC)
	}
	defer func() { currentTime = originalTime }()

	// Ingest Azure records
	records := []AzureRawRecord{
		// Valid Consumption record
		{
			MeterId:            "m001",
			ArmSkuName:         "Standard_D4s_v5",
			ArmRegionName:      "eastus2",
			ServiceFamily:      "Compute",
			ServiceName:        "Virtual Machines",
			Type:               "Consumption",
			UnitOfMeasure:      "1 Hour",
			RetailPrice:        0.376,
			SkuName:            "D4s v5",
			MeterName:          "D4s v5",
			ProductName:        "Virtual Machines D Series",
			CurrencyCode:       "USD",
			EffectiveStartDate: "2024-01-01T00:00:00Z",
		},
		// DevTest (should be filtered)
		{
			MeterId:            "m002",
			ArmSkuName:         "Standard_D4s_v5",
			ArmRegionName:      "eastus2",
			ServiceFamily:      "Compute",
			ServiceName:        "Virtual Machines",
			Type:               "DevTestConsumption",
			UnitOfMeasure:      "1 Hour",
			RetailPrice:        0.188,
			SkuName:            "D4s v5",
			MeterName:          "D4s v5",
			ProductName:        "Virtual Machines D Series",
			CurrencyCode:       "USD",
			EffectiveStartDate: "2024-01-01T00:00:00Z",
		},
	}

	ingested := pipeline.IngestAzure(records, "eastus2")
	if ingested != 1 {
		t.Errorf("Expected 1 ingested, got %d", ingested)
	}

	// Select
	selected, err := pipeline.SelectByInstanceType(ctx, "azure", "eastus2", "Standard_D4s_v5")
	if err != nil {
		t.Fatalf("Select failed: %v", err)
	}
	if selected == nil {
		t.Fatal("Expected selected candidate, got nil")
	}

	// Must be Consumption price, not DevTest
	if selected.UnitPrice != 0.376 {
		t.Errorf("Expected $0.376 (Consumption), got $%f", selected.UnitPrice)
	}

	t.Logf("✓ Pipeline correctly filtered and selected: $%.3f", selected.UnitPrice)
}

func TestPipelineAWSEndToEnd(t *testing.T) {
	pipeline := NewPipeline()
	ctx := context.Background()

	// Ingest AWS records
	records := []AWSProductWithTerms{
		// Valid Linux/Shared record
		{
			Product: AWSRawProduct{
				SKU:           "LINUX123",
				ProductFamily: "Compute Instance",
				Attributes: map[string]any{
					"location":        "US East (N. Virginia)",
					"instanceType":    "t3.medium",
					"tenancy":         "Shared",
					"operatingSystem": "Linux",
					"preInstalledSw":  "NA",
					"capacitystatus":  "Used",
				},
			},
			Terms: []AWSRawTerms{
				{
					EffectiveDate: "2024-05-01T00:00:00Z",
					PriceDimensions: map[string]AWSPriceDimension{
						"valid": {
							Unit:         "Hrs",
							Description:  "On Demand Linux t3.medium",
							PricePerUnit: map[string]string{"USD": "0.0416"},
						},
					},
				},
			},
		},
		// Windows (should be filtered)
		{
			Product: AWSRawProduct{
				SKU:           "WIN123",
				ProductFamily: "Compute Instance",
				Attributes: map[string]any{
					"location":        "US East (N. Virginia)",
					"instanceType":    "t3.medium",
					"tenancy":         "Shared",
					"operatingSystem": "Windows",
					"preInstalledSw":  "NA",
					"capacitystatus":  "Used",
				},
			},
			Terms: []AWSRawTerms{
				{
					EffectiveDate: "2024-05-01T00:00:00Z",
					PriceDimensions: map[string]AWSPriceDimension{
						"valid": {
							Unit:         "Hrs",
							Description:  "On Demand Windows t3.medium",
							PricePerUnit: map[string]string{"USD": "0.0528"},
						},
					},
				},
			},
		},
	}

	ingested := pipeline.IngestAWS(records, "us-east-1")
	if ingested != 1 {
		t.Errorf("Expected 1 ingested, got %d", ingested)
	}

	// Select
	selected, err := pipeline.SelectByInstanceType(ctx, "aws", "us-east-1", "t3.medium")
	if err != nil {
		t.Fatalf("Select failed: %v", err)
	}
	if selected == nil {
		t.Fatal("Expected selected candidate, got nil")
	}

	// Must be Linux price, not Windows
	if selected.UnitPrice != 0.0416 {
		t.Errorf("Expected $0.0416 (Linux), got $%f", selected.UnitPrice)
	}

	t.Logf("✓ Pipeline correctly filtered and selected: $%.4f", selected.UnitPrice)
}

// =============================================================================
// V1 UNSUPPORTED FEATURES DOCUMENTATION
// =============================================================================
//
// The following features are INTENTIONALLY UNSUPPORTED in v1.
// Tests document these exclusions explicitly.
//
// =============================================================================

func TestV1UnsupportedSpotPricing(t *testing.T) {
	// UNSUPPORTED: Spot / Low Priority pricing
	//
	// Spot pricing is excluded because:
	//   - Prices fluctuate based on capacity
	//   - VMs can be evicted with 2-minute warning
	//   - Not suitable for production workloads
	//   - Requires different cost estimation model
	//
	// Phase A filters out records containing "Spot" or "Low Priority"

	t.Log("✓ DOCUMENTED: Spot/Low Priority pricing is unsupported in v1")
}

func TestV1UnsupportedReservations(t *testing.T) {
	// UNSUPPORTED: Reserved Instances / Savings Plans
	//
	// Reservations are excluded because:
	//   - Require commitment tracking (1yr, 3yr)
	//   - Multiple payment options (All Upfront, Partial, No Upfront)
	//   - Amortization logic for cost calculation
	//   - Enterprise negotiated rates not in public APIs
	//
	// Phase A filters out records with type != "Consumption" (Azure)
	// Phase A only processes terms.OnDemand section (AWS)

	t.Log("✓ DOCUMENTED: Reserved Instances / Savings Plans are unsupported in v1")
}

func TestV1UnsupportedServerless(t *testing.T) {
	// UNSUPPORTED: Usage-based / Serverless pricing
	//
	// Serverless is excluded because:
	//   - Different billing model (GB-seconds, requests)
	//   - Requires usage estimation
	//   - Price dimensions vary (compute, memory, invocations)
	//   - v1 focuses on hourly VM pricing only
	//
	// CanonicalKey.BillingModel is fixed to "hourly"
	// Phase A filters unitOfMeasure to "Hour" only

	t.Log("✓ DOCUMENTED: Serverless/usage-based pricing is unsupported in v1")
}

func TestV1UnsupportedWindowsOS(t *testing.T) {
	// UNSUPPORTED: Windows / RHEL / SUSE
	//
	// Non-Linux OS is excluded because:
	//   - License costs vary significantly
	//   - Multiple variants (Windows, Windows with SQL, RHEL, SUSE)
	//   - v1 focuses on Linux-only baseline pricing
	//
	// CanonicalKey.OS is fixed to "linux"
	// Phase A filters operatingSystem == "Linux" (AWS)
	// Phase A excludes "Windows" in productName/skuName (Azure)

	t.Log("✓ DOCUMENTED: Windows/RHEL/SUSE pricing is unsupported in v1")
}

func TestV1UnsupportedDedicatedHosts(t *testing.T) {
	// UNSUPPORTED: Dedicated Hosts / Dedicated Instances
	//
	// Dedicated resources are excluded because:
	//   - Different pricing model (per-host vs per-VM)
	//   - Requires host allocation logic
	//   - v1 focuses on shared tenancy only
	//
	// Phase A filters tenancy == "Shared" (AWS)

	t.Log("✓ DOCUMENTED: Dedicated Hosts/Instances are unsupported in v1")
}
