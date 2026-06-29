package pricing

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// =============================================================================
// GCP PHASE A IMPLEMENTATION
// =============================================================================

// GCPRawSKU represents a raw SKU from GCP Cloud Billing API.
// See: https://cloud.google.com/billing/docs/reference/rest/v1/services.skus
type GCPRawSKU struct {
	Name        string `json:"name"`        // "services/6F81-5844-456A/skus/..."
	SkuId       string `json:"skuId"`       // Unique SKU identifier
	Description string `json:"description"` // "N1 Predefined Instance Core running in Americas"
	Category    struct {
		ServiceDisplayName string `json:"serviceDisplayName"` // "Compute Engine"
		ResourceFamily     string `json:"resourceFamily"`     // "Compute"
		ResourceGroup      string `json:"resourceGroup"`      // "CPU", "RAM", "N1Standard"
		UsageType          string `json:"usageType"`          // "OnDemand", "Preemptible", "Commit1Yr"
	} `json:"category"`
	ServiceRegions []string `json:"serviceRegions"` // ["us-central1", "us-east1"]
	PricingInfo    []struct {
		EffectiveTime     string `json:"effectiveTime"` // "2024-01-01T00:00:00Z"
		PricingExpression struct {
			UsageUnit                string      `json:"usageUnit"`                // "h" (hour)
			UsageUnitDescription     string      `json:"usageUnitDescription"`     // "hour"
			BaseUnit                 string      `json:"baseUnit"`                 // "s" (second)
			BaseUnitConversionFactor interface{} `json:"baseUnitConversionFactor"` // 3600 or huge numbers
			TieredRates              []struct {
				StartUsageAmount float64 `json:"startUsageAmount"`
				UnitPrice        struct {
					CurrencyCode string `json:"currencyCode"` // "USD"
					Units        string `json:"units"`        // "0"
					Nanos        int64  `json:"nanos"`        // 33000000 (0.033 USD)
				} `json:"unitPrice"`
			} `json:"tieredRates"`
		} `json:"pricingExpression"`
	} `json:"pricingInfo"`
	GeoTaxonomy struct {
		Type    string   `json:"type"`    // "REGIONAL", "MULTI_REGIONAL", "GLOBAL"
		Regions []string `json:"regions"` // ["us-central1"]
	} `json:"geoTaxonomy"`
}

// FilterGCPRecord implements Phase A eligibility filtering for GCP.
// Returns (candidate, reason) where reason is non-empty if rejected.
//
// FILTER ORDER:
//  1. serviceRegions contains target region
//  2. category.usageType == "OnDemand"
//  3. category.resourceFamily == "Compute"
//  4. Extract instance type from description
//  5. pricingInfo: usageUnit == "h" AND nanos > 0
func FilterGCPRecord(record GCPRawSKU, targetRegion string) (*PriceCandidate, string) {
	// -------------------------------------------------------------------------
	// RULE 1: serviceRegions contains target region
	// -------------------------------------------------------------------------
	regionMatch := false
	for _, region := range record.ServiceRegions {
		if region == targetRegion {
			regionMatch = true
			break
		}
	}
	if !regionMatch {
		return nil, fmt.Sprintf("serviceRegions=%v (required: %s)", record.ServiceRegions, targetRegion)
	}

	// -------------------------------------------------------------------------
	// RULE 2: category.usageType == "OnDemand" (Only strict for Compute)
	// -------------------------------------------------------------------------
	if record.Category.ResourceFamily == "Compute" && record.Category.UsageType != "OnDemand" {
		return nil, fmt.Sprintf("usageType=%q (required: OnDemand)", record.Category.UsageType)
	}

	// -------------------------------------------------------------------------
	// SERVICE SPECIFIC LOGIC
	// -------------------------------------------------------------------------
	var service, resourceType, instanceType string

	if record.Category.ResourceFamily == "Compute" {
		// Existing Compute Engine Logic
		service = "compute"
		resourceType = "vm"
		instanceType = extractGCPInstanceType(record.Description, record.Category.ResourceGroup)
		if instanceType == "" {
			return nil, fmt.Sprintf("description=%q (could not extract instance type)", record.Description)
		}
	} else {
		// Non-Compute services (Cloud SQL, Cloud Storage, Pub/Sub, etc.)
		service = strings.ToLower(strings.ReplaceAll(record.Category.ServiceDisplayName, " ", ""))
		resourceType = "generic"

		// Normalize instance_type to a region-independent, stable key.
		// Raw descriptions include region names ("running in India") which makes them
		// region-specific and impossible to match from catalog cost_lookups.
		instanceType = normalizeGCPNonComputeSKU(
			record.Description,
			record.Category.ServiceDisplayName,
			record.Category.ResourceGroup,
		)
		if instanceType == "" {
			return nil, fmt.Sprintf("description=%q (could not normalize non-compute instance type)", record.Description)
		}
	}

	// -------------------------------------------------------------------------
	// RULE 5: pricingInfo: usageUnit check (relaxed for others?)
	// -------------------------------------------------------------------------
	if len(record.PricingInfo) == 0 {
		return nil, "pricingInfo is empty"
	}

	pricing := record.PricingInfo[0] // Use first pricing entry
	// Note: We accept any unit now, not just "h", but we rely on the provider's unit.

	if len(pricing.PricingExpression.TieredRates) == 0 {
		return nil, "tieredRates is empty"
	}

	rate := pricing.PricingExpression.TieredRates[0] // Use first tier
	if rate.UnitPrice.Nanos == 0 && rate.UnitPrice.Units == "0" {
		return nil, "price is zero"
	}

	// Convert nanos to USD
	unitPrice := float64(rate.UnitPrice.Nanos) / 1_000_000_000.0
	if units := rate.UnitPrice.Units; units != "" && units != "0" {
		unitsInt, _ := strconv.ParseInt(units, 10, 64)
		unitPrice += float64(unitsInt)
	}

	// Parse effective date
	effectiveDate, err := parseGCPDate(pricing.EffectiveTime)
	if err != nil {
		return nil, fmt.Sprintf("effectiveTime=%q (parse error: %v)", pricing.EffectiveTime, err)
	}

	// -------------------------------------------------------------------------
	// BUILD CANDIDATE
	// -------------------------------------------------------------------------

	// Determine normalized billing model from the pricing unit.
	// GCP's usageUnit "h" = hourly compute, everything else = usage-based.
	// This must match the billing_model values that resolve_cost accepts.
	usageUnit := pricing.PricingExpression.UsageUnit
	billingModel := "usage-based"
	if usageUnit == "h" || usageUnit == "hour" {
		billingModel = "hourly"
	}

	candidate := &PriceCandidate{
		CanonicalKey: CanonicalKey{
			Provider:     "gcp",
			Region:       targetRegion,
			Service:      service,
			ResourceType: resourceType,
			InstanceType: instanceType,
			BillingModel: billingModel,
			OS:           "linux", // Default, ignored for non-compute
		},
		UnitPrice:     unitPrice,
		Unit:          pricing.PricingExpression.UsageUnit, // Use actual unit (e.g., "GiBy.mo")
		EffectiveDate: effectiveDate,
		Currency:      "USD",
		SourceAttributes: map[string]any{
			"sku_id":           record.SkuId,
			"description":      record.Description,
			"resource_group":   record.Category.ResourceGroup,
			"service_regions":  record.ServiceRegions,
			"original_service": record.Category.ServiceDisplayName,
		},
		SourceSKU: record.SkuId,
	}

	return candidate, ""
}

// extractGCPInstanceType extracts the GCP Compute Engine machine type from a SKU description.
// GCP Compute Engine SKUs are per-vCPU-hour or per-GB-hour, NOT per-instance.
// We store a normalized key that separates CPU pricing from RAM pricing:
//
//	"E2 Instance Core running in Americas"  → "e2-standard-cpu"
//	"E2 Instance Ram running in Americas"   → "e2-standard-ram"
//	"N2 Instance Core running in Americas"  → "n2-standard-cpu"
//	"N2D AMD Instance Core ..."             → "n2d-standard-cpu"
//
// resolve_direct multiplies by actual vCPU/GB count to get per-instance cost.
func extractGCPInstanceType(description, resourceGroup string) string {
	desc := strings.ToLower(description)
	group := strings.ToLower(resourceGroup)

	// Determine if this is CPU or RAM pricing
	isCPU := strings.Contains(desc, "core") || strings.Contains(desc, " cpu")
	isRAM := strings.Contains(desc, " ram") || strings.Contains(desc, "memory")
	resourceSuffix := "cpu"
	if isRAM && !isCPU {
		resourceSuffix = "ram"
	}

	// Machine family
	var family string
	switch {
	case strings.Contains(desc, "n2d") || strings.Contains(group, "n2d"):
		family = "n2d"
	case strings.Contains(desc, "n2") || strings.Contains(group, "n2"):
		family = "n2"
	case strings.Contains(desc, "n1") || strings.Contains(group, "n1"):
		family = "n1"
	case strings.Contains(desc, "e2") || strings.Contains(group, "e2"):
		family = "e2"
	case strings.Contains(desc, "c2d") || strings.Contains(group, "c2d"):
		family = "c2d"
	case strings.Contains(desc, "c2") || strings.Contains(group, "c2"):
		family = "c2"
	case strings.Contains(desc, "m1") || strings.Contains(group, "m1"):
		family = "m1"
	case strings.Contains(desc, "m2") || strings.Contains(group, "m2"):
		family = "m2"
	case strings.Contains(desc, "t2d") || strings.Contains(group, "t2d"):
		family = "t2d"
	case strings.Contains(desc, "t2a") || strings.Contains(group, "t2a"):
		family = "t2a"
	default:
		return "" // Unknown family
	}

	// Machine type within family
	machineType := "standard"
	switch {
	case strings.Contains(group, "highmem") || strings.Contains(desc, "highmem"):
		machineType = "highmem"
	case strings.Contains(group, "highcpu") || strings.Contains(desc, "highcpu"):
		machineType = "highcpu"
	case strings.Contains(group, "megamem") || strings.Contains(desc, "megamem"):
		machineType = "megamem"
	case strings.Contains(group, "ultramem") || strings.Contains(desc, "ultramem"):
		machineType = "ultramem"
	}

	// Final key: "{family}-{machineType}-{resourceSuffix}"
	// e.g. "e2-standard-cpu", "n2-highmem-ram", "n2d-standard-cpu"
	return fmt.Sprintf("%s-%s-%s", family, machineType, resourceSuffix)
}

// normalizeGCPNonComputeSKU produces a stable, region-independent instance_type key
// for non-Compute Engine GCP services.
//
// Raw GCP descriptions include region suffixes ("running in India", "in Americas")
// that make them region-specific and unqueryable from catalog cost_lookups.
// This function strips those and produces canonical keys like:
//
//	Cloud SQL:     "db-custom-cpu", "db-custom-ram", "db-n1-standard-2-cpu"
//	Cloud Storage: "standard-storage", "nearline-storage", "coldline-storage"
//	Cloud Run:     "cpu-second", "memory-second"
//	Pub/Sub:       "default"
//	Memorystore:   "basic", "standard"
//	App Engine:    "f1", "f2", "f4", "b1", "b2"
func normalizeGCPNonComputeSKU(description, serviceDisplayName, resourceGroup string) string {
	desc := strings.ToLower(description)
	svc := strings.ToLower(strings.ReplaceAll(serviceDisplayName, " ", ""))
	rg := strings.ToLower(resourceGroup)

	// ── Cloud SQL ────────────────────────────────────────────────────────────
	if svc == "cloudsql" {
		// Resource type: cpu vs ram vs storage
		isCore := strings.Contains(desc, "core") || strings.Contains(desc, " cpu") || rg == "pdcpu"
		isRAM := strings.Contains(desc, " ram") || strings.Contains(desc, "memory") || rg == "pdram"
		isStorage := strings.Contains(desc, "storage") || strings.Contains(desc, "ssd") || strings.Contains(desc, "hdd")

		// Machine tier: extract from description
		tier := "db-custom"
		if strings.Contains(desc, "db-custom") || strings.Contains(desc, "custom core") || strings.Contains(desc, "custom ram") {
			tier = "db-custom"
		} else if strings.Contains(desc, "n1-standard") {
			switch {
			case strings.Contains(desc, "standard-1"):  tier = "db-n1-standard-1"
			case strings.Contains(desc, "standard-2"):  tier = "db-n1-standard-2"
			case strings.Contains(desc, "standard-4"):  tier = "db-n1-standard-4"
			case strings.Contains(desc, "standard-8"):  tier = "db-n1-standard-8"
			case strings.Contains(desc, "standard-16"): tier = "db-n1-standard-16"
			case strings.Contains(desc, "standard-32"): tier = "db-n1-standard-32"
			default:                                     tier = "db-n1-standard"
			}
		} else if strings.Contains(desc, "n2-standard") {
			switch {
			case strings.Contains(desc, "standard-2"):  tier = "db-n2-standard-2"
			case strings.Contains(desc, "standard-4"):  tier = "db-n2-standard-4"
			case strings.Contains(desc, "standard-8"):  tier = "db-n2-standard-8"
			default:                                     tier = "db-n2-standard"
			}
		} else if strings.Contains(desc, "highmem") {
			tier = "db-highmem"
		} else if strings.Contains(desc, "highcpu") {
			tier = "db-highcpu"
		} else if strings.Contains(desc, "micro") || strings.Contains(desc, "f1") {
			tier = "db-f1-micro"
		} else if strings.Contains(desc, "small") || strings.Contains(desc, "g1") {
			tier = "db-g1-small"
		}

		switch {
		case isCore:    return tier + "-cpu"
		case isRAM:     return tier + "-ram"
		case isStorage: return tier + "-storage"
		default:        return tier + "-cpu" // default to cpu if ambiguous
		}
	}

	// ── Cloud Storage ────────────────────────────────────────────────────────
	if svc == "cloudstorage" || strings.Contains(desc, "cloud storage") {
		switch {
		case strings.Contains(desc, "nearline"):   return "nearline-storage"
		case strings.Contains(desc, "coldline"):   return "coldline-storage"
		case strings.Contains(desc, "archive"):    return "archive-storage"
		case strings.Contains(desc, "standard"):   return "standard-storage"
		default:                                    return "standard-storage"
		}
	}

	// ── Cloud Run / Cloud Run Functions ──────────────────────────────────────
	if strings.Contains(svc, "cloudrun") {
		switch {
		case strings.Contains(desc, "cpu"):    return "cpu-second"
		case strings.Contains(desc, "memory"): return "memory-second"
		case strings.Contains(desc, "request"):return "request"
		default:                               return "cpu-second"
		}
	}

	// ── Cloud Pub/Sub ────────────────────────────────────────────────────────
	if strings.Contains(svc, "pub") && strings.Contains(svc, "sub") {
		return "default"
	}

	// ── Memorystore (Redis / Memcached) ───────────────────────────────────────
	if strings.Contains(svc, "memorystore") {
		switch {
		case strings.Contains(desc, "standard"):  return "standard"
		case strings.Contains(desc, "basic"):     return "basic"
		default:                                   return "basic"
		}
	}

	// ── App Engine ────────────────────────────────────────────────────────────
	if strings.Contains(svc, "appengine") {
		for _, cls := range []string{"f4_1g", "f4", "f2", "f1", "b8", "b4_1g", "b4", "b2", "b1"} {
			if strings.Contains(desc, cls) {
				return cls
			}
		}
		if strings.Contains(desc, "instance") {
			return "f1" // default standard frontend instance
		}
	}

	// ── Networking / Load Balancing ───────────────────────────────────────────
	if strings.Contains(svc, "networking") || strings.Contains(svc, "loadbalancing") {
		if strings.Contains(desc, "forwarding rule") {
			return "forwarding-rule"
		}
		if strings.Contains(desc, "ingress") {
			return "ingress-data"
		}
		return "network-data"
	}

	// ── Apigee ────────────────────────────────────────────────────────────────
	if strings.Contains(svc, "apigee") {
		if strings.Contains(desc, "comprehensive") {
			return "apigee-active-comprehensive-environment-usage-hours"
		}
		if strings.Contains(desc, "base") {
			return "apigee-active-base-environment-usage-hours"
		}
		return "apigee-active-base-environment-usage-hours"
	}

	// ── Secret Manager ────────────────────────────────────────────────────────
	if strings.Contains(svc, "secretmanager") {
		if strings.Contains(desc, "version") || strings.Contains(desc, "replica") {
			return "secret-version-replica-storage"
		}
		return "secret-access"
	}

	// ── Cloud KMS ────────────────────────────────────────────────────────────
	if strings.Contains(svc, "cloudkeymanagement") || strings.Contains(svc, "kms") {
		if strings.Contains(desc, "software") || strings.Contains(desc, "symmetric") {
			return "cryptographic-operations-with-a-software-symmetric-key"
		}
		return "cryptographic-operations"
	}

	// ── BigQuery ──────────────────────────────────────────────────────────────
	if svc == "bigquery" {
		if strings.Contains(desc, "storage") {
			return "active-logical-storage"
		}
		return "on-demand-query"
	}

	// ── Fallback: strip region suffixes and sanitize ──────────────────────────
	// Remove common region suffix patterns like "running in India", "in Americas", etc.
	for _, suffix := range []string{
		"running in india", "running in americas", "running in europe",
		"running in asia", "running in us", "in india", "in americas",
		"in europe", "in asia", "in us",
	} {
		if idx := strings.Index(desc, suffix); idx > 0 {
			desc = strings.TrimSpace(desc[:idx])
			break
		}
	}
	key := strings.ReplaceAll(desc, " ", "-")
	key = strings.ReplaceAll(key, "(", "")
	key = strings.ReplaceAll(key, ")", "")
	key = strings.ReplaceAll(key, ":", "")
	if len(key) > 64 {
		key = key[:64]
	}
	return key
}

// parseGCPDate parses GCP date format (RFC3339).
func parseGCPDate(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, fmt.Errorf("empty date")
	}
	return time.Parse(time.RFC3339, s)
}

// GCPRegionMapping maps GCP region codes (already normalized).
// GCP uses region codes directly (us-central1, europe-west1, etc.)
func GCPRegionMapping(region string) string {
	return region // GCP regions are already in canonical form
}
