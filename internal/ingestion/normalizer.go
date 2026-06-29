package ingestion

// =============================================================================
// DEPRECATED: OLD NORMALIZER
// =============================================================================
//
// This file contains the OLD filtering/normalization logic which has been
// REPLACED by the new Phase A eligibility system in pricing/eligibility.go.
//
// ALL METHODS IN THIS FILE ARE DISABLED AND WILL PANIC IF CALLED.
//
// The old logic had the following violations (see pricing specification):
//   - Azure: Missing type=="Consumption" filter
//   - Azure: Missing Spot/Low Priority exclusion
//   - Azure: Using meterId instead of armSkuName for SKU
//   - AWS: Missing tenancy=="Shared" filter
//   - AWS: Missing operatingSystem=="Linux" filter
//   - AWS: Taking first priceDimension without unit validation
//
// NEW CODE PATH:
//   Use ingestion.AzureIngesterV2 and ingestion.AWSIngesterV2 which call
//   pricing.FilterAzureRecord and pricing.FilterAWSRecord from eligibility.go.
//
// =============================================================================

import (
	"github.com/cost-engine/cost-engine/internal/pricing"
)

// Normalizer is DEPRECATED. Use pricing.FilterAzureRecord / pricing.FilterAWSRecord instead.
//
// DEPRECATED: This struct exists only for compile-time compatibility.
// All methods will panic at runtime.
type Normalizer struct {
	allowedRegions  map[string]bool
	allowedServices map[string]bool
}

// NewNormalizer is DEPRECATED.
//
// DEPRECATED: Use AzureIngesterV2 or AWSIngesterV2 which use the new Phase A eligibility.
// This function panics to prevent accidental use of old code path.
func NewNormalizer(regions []string, services []string) *Normalizer {
	panic("DEPRECATED: NewNormalizer is disabled. Use AzureIngesterV2/AWSIngesterV2 with Phase A eligibility (pricing/eligibility.go)")
}

// FilterAWSRecord is DEPRECATED.
//
// DEPRECATED: Use pricing.FilterAWSRecord from eligibility.go instead.
// This method panics to prevent accidental use of old code path.
func (n *Normalizer) FilterAWSRecord(sku, instanceFamily, location, pricingModel string, attributes map[string]any) bool {
	panic("DEPRECATED: FilterAWSRecord is disabled. Use pricing.FilterAWSRecord from eligibility.go")
}

// FilterGCPRecord is DEPRECATED.
//
// DEPRECATED: GCP is not supported in v1.
// This method panics to prevent accidental use.
func (n *Normalizer) FilterGCPRecord(displayName, region, serviceDescription string) bool {
	panic("DEPRECATED: FilterGCPRecord is disabled. GCP is not supported in v1")
}

// FilterAzureRecord is DEPRECATED.
//
// DEPRECATED: Use pricing.FilterAzureRecord from eligibility.go instead.
// This method panics to prevent accidental use of old code path.
func (n *Normalizer) FilterAzureRecord(location, serviceName, meterType string) bool {
	panic("DEPRECATED: FilterAzureRecord is disabled. Use pricing.FilterAzureRecord from eligibility.go")
}

// NormalizeAWSPrice is DEPRECATED.
//
// DEPRECATED: Use pricing.FilterAWSRecord which returns PriceCandidate directly.
// This function panics to prevent accidental use of old code path.
func NormalizeAWSPrice(provider, sku, productFamily, location, priceStr string, attributes map[string]any) (*pricing.NormalizedPrice, error) {
	panic("DEPRECATED: NormalizeAWSPrice is disabled. Use pricing.FilterAWSRecord from eligibility.go")
}

// NormalizeGCPPrice is DEPRECATED.
//
// DEPRECATED: GCP is not supported in v1.
// This function panics to prevent accidental use.
func NormalizeGCPPrice(provider, sku, displayName, region, priceStr string, billingModel string, attributes map[string]any) (*pricing.NormalizedPrice, error) {
	panic("DEPRECATED: NormalizeGCPPrice is disabled. GCP is not supported in v1")
}

// NormalizeAzurePrice is DEPRECATED.
//
// DEPRECATED: Use pricing.FilterAzureRecord which returns PriceCandidate directly.
// This function panics to prevent accidental use of old code path.
func NormalizeAzurePrice(provider, meterId, meterName, location, priceStr string, attributes map[string]any) (*pricing.NormalizedPrice, error) {
	panic("DEPRECATED: NormalizeAzurePrice is disabled. Use pricing.FilterAzureRecord from eligibility.go")
}
