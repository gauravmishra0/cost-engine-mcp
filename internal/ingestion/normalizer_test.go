package ingestion

import (
	"testing"
)

// =============================================================================
// SMOKE TESTS: OLD NORMALIZER IS UNREACHABLE
// =============================================================================
//
// These tests prove that the old normalizer code path is disabled and will
// panic if anyone attempts to use it. This ensures all code uses the new
// Phase A eligibility system from pricing/eligibility.go.
//
// =============================================================================

func TestOldNormalizerIsPanicsOnConstruction(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Error("NewNormalizer should panic but didn't")
		} else {
			t.Logf("✓ NewNormalizer correctly panics: %v", r)
		}
	}()

	// This MUST panic - old code path is disabled
	_ = NewNormalizer([]string{"us-east-1"}, []string{"compute"})

	t.Error("Should not reach here - NewNormalizer should have panicked")
}

func TestOldFilterAWSRecordPanics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Error("FilterAWSRecord should panic but didn't")
		} else {
			t.Logf("✓ FilterAWSRecord correctly panics: %v", r)
		}
	}()

	// Create a nil normalizer (bypasses NewNormalizer panic)
	n := &Normalizer{}

	// This MUST panic - old code path is disabled
	_ = n.FilterAWSRecord("sku", "family", "location", "OnDemand", nil)

	t.Error("Should not reach here - FilterAWSRecord should have panicked")
}

func TestOldFilterAzureRecordPanics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Error("FilterAzureRecord should panic but didn't")
		} else {
			t.Logf("✓ FilterAzureRecord correctly panics: %v", r)
		}
	}()

	// Create a nil normalizer (bypasses NewNormalizer panic)
	n := &Normalizer{}

	// This MUST panic - old code path is disabled
	_ = n.FilterAzureRecord("US East", "Virtual Machines", "Consumption")

	t.Error("Should not reach here - FilterAzureRecord should have panicked")
}

func TestOldNormalizeAWSPricePanics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Error("NormalizeAWSPrice should panic but didn't")
		} else {
			t.Logf("✓ NormalizeAWSPrice correctly panics: %v", r)
		}
	}()

	// This MUST panic - old code path is disabled
	_, _ = NormalizeAWSPrice("aws", "sku", "family", "location", "0.10", nil)

	t.Error("Should not reach here - NormalizeAWSPrice should have panicked")
}

func TestOldNormalizeAzurePricePanics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Error("NormalizeAzurePrice should panic but didn't")
		} else {
			t.Logf("✓ NormalizeAzurePrice correctly panics: %v", r)
		}
	}()

	// This MUST panic - old code path is disabled
	_, _ = NormalizeAzurePrice("azure", "meter", "name", "location", "0.10", nil)

	t.Error("Should not reach here - NormalizeAzurePrice should have panicked")
}

// =============================================================================
// DOCUMENTATION: Code paths removed/bypassed
// =============================================================================
//
// The following code paths have been DISABLED by making them panic:
//
// 1. ingestion.NewNormalizer()
//    - Old: Created normalizer with region/service filters
//    - New: PANICS - use AzureIngesterV2/AWSIngesterV2 instead
//
// 2. Normalizer.FilterAWSRecord()
//    - Old: Filtered by instanceFamily, location, pricingModel only
//    - Violations: Missing tenancy, operatingSystem, preInstalledSw, capacitystatus
//    - New: PANICS - use pricing.FilterAWSRecord from eligibility.go
//
// 3. Normalizer.FilterAzureRecord()
//    - Old: Filtered by location, serviceName, meterType only
//    - Violations: Missing type=="Consumption", Spot exclusion, armSkuName
//    - New: PANICS - use pricing.FilterAzureRecord from eligibility.go
//
// 4. NormalizeAWSPrice()
//    - Old: Created NormalizedPrice with wrong SKU handling
//    - New: PANICS - pricing.FilterAWSRecord returns PriceCandidate directly
//
// 5. NormalizeAzurePrice()
//    - Old: Used meterId as SKU instead of armSkuName
//    - New: PANICS - pricing.FilterAzureRecord returns PriceCandidate directly
//
// 6. ingestion.NewAWSIngester() / ingestion.NewAzureIngester()
//    - These still exist but require Normalizer which now panics
//    - Effectively disabled by transitive dependency on NewNormalizer
//
// NEW CODE PATH:
//   ingestion.AzureIngesterV2 → pricing.FilterAzureRecord → PriceCandidate
//   ingestion.AWSIngesterV2 → pricing.FilterAWSRecord → PriceCandidate
//
// =============================================================================
