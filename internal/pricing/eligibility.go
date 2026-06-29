package pricing

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// =============================================================================
// PHASE A: ELIGIBILITY FILTERING + NORMALIZATION
// =============================================================================
//
// This file implements pure functions for filtering raw provider pricing records
// into PriceCandidate objects suitable for Phase B selection.
//
// INTENT (v1 - FIXED):
//   - Environment: Production
//   - Purchase model: On-Demand
//   - Tenancy: Shared
//   - OS: Linux
//   - Pricing scope: Public list price
//   - Time: Currently effective
//
// NO PRICE COMPARISON OR SELECTION HAPPENS HERE.
// This is purely about determining eligibility based on intent.
// =============================================================================

// CanonicalKey uniquely identifies a price for comparison purposes.
// Only prices with identical canonical keys are comparable.
type CanonicalKey struct {
	Provider     string // "aws", "azure", "gcp"
	Region       string // Normalized region code (e.g., "us-east-1", "eastus2")
	Service      string // "compute", "serverless"
	ResourceType string // "vm", "lambda", "function"
	InstanceType string // armSkuName for Azure, instanceType for AWS
	BillingModel string // "hourly", "usage-based"
	OS           string // "linux", "windows"
}

// String returns a human-readable representation of the canonical key.
func (k CanonicalKey) String() string {
	return fmt.Sprintf("(%s, %s, %s, %s, %s, %s, %s)",
		k.Provider, k.Region, k.Service, k.ResourceType,
		k.InstanceType, k.BillingModel, k.OS)
}

// PriceCandidate represents a price record that passed Phase A eligibility.
// Multiple candidates may exist for the same CanonicalKey - Phase B selects among them.
type PriceCandidate struct {
	CanonicalKey
	UnitPrice        float64        // Price per unit (e.g., per hour)
	Unit             string         // Normalized unit: "hour", "gb-second", "request"
	EffectiveDate    time.Time      // When this price became effective
	Currency         string         // "USD"
	SourceAttributes map[string]any // Original provider attributes for audit
	SourceSKU        string         // Original provider SKU/meterId for reference
}

// EligibilityResult contains the output of Phase A processing.
type EligibilityResult struct {
	Candidates []PriceCandidate // Records that passed eligibility
	Rejected   int              // Count of rejected records
	Errors     []string         // Non-fatal errors encountered
}

// =============================================================================
// AZURE PHASE A IMPLEMENTATION
// =============================================================================

// AzureRawRecord represents a raw item from Azure Retail Pricing API.
// See: https://learn.microsoft.com/en-us/rest/api/cost-management/retail-prices/azure-retail-prices
type AzureRawRecord struct {
	// Identity fields
	MeterId       string `json:"meterId"`
	SkuId         string `json:"skuId"`
	ProductId     string `json:"productId"`
	ArmSkuName    string `json:"armSkuName"`    // CANONICAL VM IDENTIFIER
	ArmRegionName string `json:"armRegionName"` // CANONICAL REGION IDENTIFIER

	// Classification fields
	ServiceFamily    string `json:"serviceFamily"`    // "Compute", "Storage", etc.
	ServiceName      string `json:"serviceName"`      // "Virtual Machines", "Azure Functions"
	ProductName      string `json:"productName"`      // Full product name
	SkuName          string `json:"skuName"`          // Human-readable SKU
	MeterName        string `json:"meterName"`        // Meter description
	MeterCategory    string `json:"meterCategory"`    // Meter category
	MeterSubCategory string `json:"meterSubCategory"` // Meter subcategory

	// Intent fields (CRITICAL FOR FILTERING)
	Type          string `json:"type"`          // "Consumption", "Reservation", "DevTestConsumption"
	UnitOfMeasure string `json:"unitOfMeasure"` // "1 Hour", "1 GB", etc.

	// Pricing fields
	RetailPrice          float64 `json:"retailPrice"`
	UnitPrice            float64 `json:"unitPrice"`
	CurrencyCode         string  `json:"currencyCode"`
	IsPrimaryMeterRegion bool    `json:"isPrimaryMeterRegion"`

	// Temporal fields
	EffectiveStartDate string `json:"effectiveStartDate"` // ISO 8601
	EffectiveEndDate   string `json:"effectiveEndDate"`   // ISO 8601 or empty

	// Location fields
	Location string `json:"location"` // Display name (e.g., "US East 2")
}

// FilterAzureRecord implements Phase A eligibility filtering for Azure.
// Returns (candidate, reason) where reason is non-empty if rejected.
//
// FILTER ORDER (per spec):
//  1. serviceFamily == "Compute"
//  2. serviceName == "Virtual Machines"
//  3. type == "Consumption"
//  4. unitOfMeasure contains "Hour"
//  5. armRegionName matches target region
//  6. NOW within effectiveStartDate/effectiveEndDate
//  7. EXCLUDE: DevTest, Spot, Low Priority
func FilterAzureRecord(record AzureRawRecord, targetRegion string, now time.Time) (*PriceCandidate, string) {

	// -------------------------------------------------------------------------
	// PRODUCT IDENTIFICATION
	// -------------------------------------------------------------------------
	family := record.ServiceFamily
	service := record.ServiceName

	isCompute := family == "Compute" && service == "Virtual Machines"
	isDatabase := family == "Databases" && (strings.Contains(service, "SQL") || strings.Contains(service, "Database"))
	isStorage := family == "Storage"

	// No longer rejecting unknown services to allow "all services in region" sync.
	// Identification continues below for known categories.

	// -------------------------------------------------------------------------
	// RULE 3: type == "Consumption" (CRITICAL - INTENT FILTER)
	// -------------------------------------------------------------------------
	if record.Type != "Consumption" {
		return nil, fmt.Sprintf("type=%q (required: Consumption)", record.Type)
	}

	// -------------------------------------------------------------------------
	// RULE 4: unitOfMeasure
	// -------------------------------------------------------------------------
	// Enforcement: Known Compute/DB services usually require hourly pricing.
	// Other services (Storage, Networking, etc.) can have various units.
	if (isCompute || isDatabase) && !strings.Contains(record.UnitOfMeasure, "Hour") {
		return nil, fmt.Sprintf("unitOfMeasure=%q (required: Hourly for compute/DB)", record.UnitOfMeasure)
	}

	// -------------------------------------------------------------------------
	// RULE 5: armRegionName == target region
	// -------------------------------------------------------------------------
	if record.ArmRegionName != targetRegion {
		return nil, fmt.Sprintf("armRegionName=%q (required: %s)", record.ArmRegionName, targetRegion)
	}

	// -------------------------------------------------------------------------
	// RULE 6: NOW within effectiveStartDate/effectiveEndDate
	// Spec: "NOW is within effectiveStartDate / effectiveEndDate"
	// Records with future start dates or past end dates are not currently valid.
	// -------------------------------------------------------------------------
	effectiveStart, err := parseAzureDate(record.EffectiveStartDate)
	if err != nil {
		return nil, fmt.Sprintf("invalid effectiveStartDate=%q: %v", record.EffectiveStartDate, err)
	}
	if now.Before(effectiveStart) {
		return nil, fmt.Sprintf("effectiveStartDate=%s is in future", record.EffectiveStartDate)
	}

	if record.EffectiveEndDate != "" {
		effectiveEnd, err := parseAzureDate(record.EffectiveEndDate)
		if err != nil {
			return nil, fmt.Sprintf("invalid effectiveEndDate=%q: %v", record.EffectiveEndDate, err)
		}
		if now.After(effectiveEnd) {
			return nil, fmt.Sprintf("effectiveEndDate=%s is in past", record.EffectiveEndDate)
		}
	}

	// -------------------------------------------------------------------------
	// RULE 7a: EXCLUDE DevTest
	// Spec: "EXCLUDE if type == 'DevTestConsumption'"
	// Note: Already covered by type == "Consumption" check, but belt-and-suspenders.
	// Also check skuName/meterName for DevTest variants that might slip through.
	// -------------------------------------------------------------------------
	if strings.Contains(strings.ToLower(record.SkuName), "devtest") ||
		strings.Contains(strings.ToLower(record.MeterName), "devtest") {
		return nil, "contains 'DevTest' in skuName or meterName"
	}

	// -------------------------------------------------------------------------
	// RULE 7b: EXCLUDE Spot
	// Spec: "EXCLUDE if skuName contains 'Spot' OR meterName contains 'Spot'"
	// Azure Spot VMs are significantly cheaper but can be evicted.
	// -------------------------------------------------------------------------
	if strings.Contains(record.SkuName, "Spot") ||
		strings.Contains(record.MeterName, "Spot") {
		return nil, "contains 'Spot' in skuName or meterName"
	}

	// -------------------------------------------------------------------------
	// RULE 7c: EXCLUDE Low Priority
	// Spec: "EXCLUDE if skuName contains 'Low Priority'"
	// Low Priority VMs (legacy term for Spot) must also be excluded.
	// -------------------------------------------------------------------------
	if strings.Contains(record.SkuName, "Low Priority") {
		return nil, "contains 'Low Priority' in skuName"
	}

	// -------------------------------------------------------------------------
	// RULE 8: EXCLUDE Windows (Intent: OS = Linux)
	// Spec: Intent includes "OS: Linux"
	// Azure encodes OS in productName or skuName.
	// -------------------------------------------------------------------------
	if strings.Contains(record.ProductName, "Windows") ||
		strings.Contains(record.SkuName, "Windows") {
		return nil, "contains 'Windows' in productName or skuName (intent: Linux)"
	}

	// -------------------------------------------------------------------------
	// RULE 9: armSkuName must be present
	// Spec: "Group identity by armSkuName"
	// This is the canonical VM identifier. Without it, we can't group prices.
	// -------------------------------------------------------------------------
	if record.ArmSkuName == "" {
		return nil, "armSkuName is empty (required for canonical key)"
	}

	// -------------------------------------------------------------------------
	// RULE 10: Price must be positive
	// Zero-priced records are placeholders or free tier, not production pricing.
	// -------------------------------------------------------------------------
	if record.RetailPrice <= 0 {
		return nil, fmt.Sprintf("retailPrice=%f (must be > 0)", record.RetailPrice)
	}

	// -------------------------------------------------------------------------
	// PASSED ALL ELIGIBILITY FILTERS - CREATE CANDIDATE
	// -------------------------------------------------------------------------
	var serviceType, resourceType, billingModel string
	switch {
	case isCompute:
		serviceType = "compute"
		resourceType = "vm"
		billingModel = "hourly"
	case isDatabase && strings.Contains(service, "SQL"):
		serviceType = "database"
		resourceType = "sql-db"
		billingModel = "hourly"
	case isDatabase && strings.Contains(service, "Cosmos"):
		serviceType = "database"
		resourceType = "nosql"
		billingModel = "usage-based"
	case family == "Compute" && service == "Functions":
		serviceType = "serverless"
		resourceType = "function"
		billingModel = "usage-based"
	case isStorage:
		serviceType = "storage"
		resourceType = "storage-account"
		billingModel = "usage-based"
	default:
		serviceType = "other"
		resourceType = "other"
		billingModel = "hourly"
	}

	candidate := &PriceCandidate{
		CanonicalKey: CanonicalKey{
			Provider:     "azure",
			Region:       record.ArmRegionName,
			Service:      serviceType,
			ResourceType: resourceType,
			InstanceType: func() string {
				if record.ArmSkuName != "" {
					return record.ArmSkuName
				}
				if record.SkuName != "" {
					return record.SkuName
				}
				return record.MeterName
			}(),
			BillingModel: billingModel,
			OS:           "linux",
		},
		UnitPrice:     record.RetailPrice,
		Unit:          "hour",
		EffectiveDate: effectiveStart,
		Currency:      record.CurrencyCode,
		SourceSKU:     record.MeterId,
		SourceAttributes: map[string]any{
			"service_family":    record.ServiceFamily,
			"service_name":      record.ServiceName,
			"meter_id":          record.MeterId,
			"sku_id":            record.SkuId,
			"product_id":        record.ProductId,
			"sku_name":          record.SkuName,
			"meter_name":        record.MeterName,
			"product_name":      record.ProductName,
			"unit_of_measure":   record.UnitOfMeasure,
			"type":              record.Type,
			"effective_start":   record.EffectiveStartDate,
			"effective_end":     record.EffectiveEndDate,
			"is_primary_region": record.IsPrimaryMeterRegion,
		},
	}

	return candidate, ""
}

// ProcessAzureRecords processes a batch of Azure raw records through Phase A.
// Returns all candidates that passed eligibility plus statistics.
func ProcessAzureRecords(records []AzureRawRecord, targetRegion string, now time.Time) EligibilityResult {
	result := EligibilityResult{
		Candidates: make([]PriceCandidate, 0),
		Errors:     make([]string, 0),
	}

	for _, record := range records {
		candidate, reason := FilterAzureRecord(record, targetRegion, now)
		if candidate != nil {
			result.Candidates = append(result.Candidates, *candidate)
		} else {
			result.Rejected++
			// Only log unique/interesting rejections
			if strings.Contains(reason, "type=") && !strings.Contains(reason, "Consumption") {
				result.Errors = append(result.Errors, fmt.Sprintf("meterId=%s: %s", record.MeterId, reason))
			}
		}
	}

	return result
}

// parseAzureDate parses Azure date format (ISO 8601).
func parseAzureDate(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, fmt.Errorf("empty date")
	}
	// Azure uses ISO 8601: "2024-01-15T00:00:00Z"
	formats := []string{
		time.RFC3339,
		"2006-01-02T15:04:05Z",
		"2006-01-02",
	}
	for _, format := range formats {
		if t, err := time.Parse(format, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized format: %s", s)
}

// =============================================================================
// AWS PHASE A IMPLEMENTATION
// =============================================================================

// AWSRawProduct represents a product from AWS EC2 pricing JSON.
// Located at: products[sku]
type AWSRawProduct struct {
	SKU           string         `json:"sku"`
	ProductFamily string         `json:"productFamily"`
	Attributes    map[string]any `json:"attributes"`
}

// AWSRawTerms represents the OnDemand terms for a product.
// Located at: terms.OnDemand[sku][termCode]
type AWSRawTerms struct {
	OfferTermCode   string                       `json:"offerTermCode"`
	EffectiveDate   string                       `json:"effectiveDate"` // ISO 8601
	PriceDimensions map[string]AWSPriceDimension `json:"priceDimensions"`
}

// AWSPriceDimension represents a single price dimension.
// Located at: terms.OnDemand[sku][termCode].priceDimensions[rateCode]
type AWSPriceDimension struct {
	RateCode     string            `json:"rateCode"`
	Description  string            `json:"description"`
	Unit         string            `json:"unit"`         // "Hrs", "GB", "Quantity"
	PricePerUnit map[string]string `json:"pricePerUnit"` // {"USD": "0.096"}
	BeginRange   string            `json:"beginRange"`
	EndRange     string            `json:"endRange"`
}

// AWSProductWithTerms combines product attributes with its OnDemand terms.
type AWSProductWithTerms struct {
	Product AWSRawProduct
	Terms   []AWSRawTerms // May have multiple term entries
}

// FilterAWSRecord implements Phase A eligibility filtering for AWS.
// Returns (candidate, reason) where reason is non-empty if rejected.
//
// FILTER ORDER (per spec):
//  1. location == target region
//  2. tenancy == "Shared"
//  3. operatingSystem == "Linux"
//  4. preInstalledSw == "NA"
//  5. capacitystatus == "Used"
//  6. instanceType must be present
//  7. priceDimensions: unit == "Hrs" AND USD > 0
//  8. description contains "On Demand"
func FilterAWSRecord(record AWSProductWithTerms, targetRegion string) (*PriceCandidate, string) {
	attrs := record.Product.Attributes

	// Helper to get string attribute
	getStr := func(key string) string {
		if v, ok := attrs[key].(string); ok {
			return v
		}
		return ""
	}

	// -------------------------------------------------------------------------
	// RULE 1: location == target region
	// -------------------------------------------------------------------------
	location := getStr("location")
	regionCode := AWSRegionMapping(location)
	if regionCode != targetRegion {
		return nil, fmt.Sprintf("location=%q -> region=%q (required: %s)", location, regionCode, targetRegion)
	}

	// -------------------------------------------------------------------------
	// PRODUCT IDENTIFICATION & NORMALIZATION
	// -------------------------------------------------------------------------
	family := record.Product.ProductFamily

	// AWS Fargate (AmazonECS, family="Compute") has no instanceType attribute and a
	// lowercase "hours" unit with a description lacking the "on demand" tag — so it
	// needs special handling below to ingest its per-vCPU and per-GB SKUs.
	usageType := getStr("usagetype")
	isFargate := strings.Contains(usageType, "Fargate")

	var service, resourceType, billingModel string
	// Core compute/DB/cache families (original)
	isCompute := family == "Compute Instance"
	isDatabase := family == "Database Instance"
	isCache := family == "Cache Instance"
	isServerless := family == "Serverless" || family == "Lambda Function"
	isNoSQL := family == "NoSQL Database" ||
		family == "Amazon DynamoDB PayPerRequest Throughput" ||
		family == "DDB-Operation-ReplicatedWrite"
	// Extended families for the 48 curated services
	isContainerCompute := family == "Compute" || family == "Compute Metering" // ECS, EKS, AppRunner
	isMLCompute := family == "ML Instance" || family == "AWS Training"         // SageMaker instances
	isMLServerless := family == "ML Serverless"                                // SageMaker Serverless
	isServerlessDB := family == "ServerlessV2"                                 // Aurora Serverless v2
	isCacheExtended := family == "Amazon MemoryDB" || family == "ElastiCache Serverless"
	isStorage := family == "Storage" || family == "Database Storage" ||
		family == "Provisioned Throughput" || family == "Provisioned IOPS" ||
		family == "AWS Backup Storage" || family == "EC2 Container Registry"
	isLoadBalancer := strings.HasPrefix(family, "Load Balancer")
	isDataTransfer := family == "Data Transfer"
	isVPCNetwork := family == "VpcEndpoint" || family == "Cloud Connectivity" ||
		family == "VPC Peering" || family == "VPC Route Server"
	isAnalytics := family == "AWS Glue" || family == "Kinesis Streams" ||
		strings.Contains(family, "Kafka") || strings.Contains(family, "MSK")
	isMessaging := family == "Message Delivery" || family == "Bundle"
	isSecurity := family == "Secret"
	isLightsailCompute := strings.HasPrefix(family, "Lightsail")

	switch {
	case isCompute:
		service = "compute"
		resourceType = "vm"
		billingModel = "hourly"
	case isContainerCompute || family == "Lightsail Containers":
		service = "compute"
		resourceType = "container"
		billingModel = "hourly"
	case isLightsailCompute:
		service = "compute"
		resourceType = "vm"
		billingModel = "hourly"
	case isMLCompute:
		service = "compute"
		resourceType = "ml-instance"
		billingModel = "hourly"
	case isMLServerless:
		service = "serverless"
		resourceType = "ml-function"
		billingModel = "usage-based"
	case isDatabase:
		service = "database"
		resourceType = "db-instance"
		billingModel = "hourly"
	case isServerlessDB:
		service = "database"
		resourceType = "db-serverless"
		billingModel = "hourly"
	case isCache || isCacheExtended:
		service = "cache"
		resourceType = "cache-instance"
		billingModel = "hourly"
	case isServerless:
		service = "serverless"
		resourceType = "lambda"
		billingModel = "usage-based"
	case isNoSQL:
		service = "database"
		resourceType = "nosql"
		billingModel = "usage-based"
	case isStorage:
		service = "storage"
		resourceType = "storage"
		billingModel = "monthly"
	case isLoadBalancer:
		service = "network"
		resourceType = "load-balancer"
		billingModel = "hourly"
	case isDataTransfer:
		service = "network"
		resourceType = "data-transfer"
		billingModel = "usage-based"
	case isVPCNetwork:
		service = "network"
		resourceType = "vpc"
		billingModel = "hourly"
	case isAnalytics:
		service = "analytics"
		resourceType = "streaming"
		billingModel = "hourly"
	case isMessaging:
		service = "messaging"
		resourceType = "notification"
		billingModel = "usage-based"
	case isSecurity:
		service = "security"
		resourceType = "secret"
		billingModel = "monthly"
	default:
		return nil, fmt.Sprintf("productFamily=%q (unsupported service family)", family)
	}

	// -------------------------------------------------------------------------
	// RULE 6: instanceType / Identifier must be present
	// -------------------------------------------------------------------------
	instanceType := getStr("instanceType")
	// AWS Fargate: derive a stable per-resource key from usagetype so the per-vCPU
	// and per-GB prices are individually queryable. resolve_direct.go multiplies
	// these by the task's vCPU and memory to compute true Fargate cost.
	// Linux x86 (default): fargate-vcpu / fargate-gb. Other variants keyed distinctly.
	if isFargate && instanceType == "" {
		switch {
		case strings.Contains(usageType, "EphemeralStorage"):
			instanceType = "fargate-ephemeral-gb"
		case strings.Contains(usageType, "ARM"):
			if strings.Contains(usageType, "vCPU") {
				instanceType = "fargate-arm-vcpu"
			} else {
				instanceType = "fargate-arm-gb"
			}
		case strings.Contains(usageType, "Windows"):
			if strings.Contains(usageType, "CPU") {
				instanceType = "fargate-windows-vcpu"
			} else {
				instanceType = "fargate-windows-gb"
			}
		case strings.Contains(usageType, "vCPU"):
			instanceType = "fargate-vcpu"
		case strings.Contains(usageType, "GB-Hours"):
			instanceType = "fargate-gb"
		}
	}
	if isDatabase && instanceType == "" {
		instanceType = getStr("databaseEngine")
	}
	if isServerless && instanceType == "" {
		instanceType = "lambda"
	}
	if isNoSQL && instanceType == "" {
		instanceType = "dynamodb"
	}
	// Fallback for extended families that use different attribute names
	if instanceType == "" {
		for _, key := range []string{"volumeType", "storageClass", "storageType", "group", "capacityType", "instanceFamily", "featureName"} {
			if v := getStr(key); v != "" {
				instanceType = v
				break
			}
		}
	}
	if instanceType == "" {
		// Last resort: normalize product family name as the identifier
		replacer := strings.NewReplacer(" ", "-", "(", "", ")", "")
		instanceType = strings.ToLower(replacer.Replace(family))
	}

	// -------------------------------------------------------------------------
	// INTENT FILTERS (Service Specific)
	// -------------------------------------------------------------------------
	tenancy := getStr("tenancy")
	os := getStr("operatingSystem")
	preInstalledSw := getStr("preInstalledSw")
	capacityStatus := getStr("capacitystatus")

	if isCompute {
		if tenancy != "Shared" {
			return nil, fmt.Sprintf("tenancy=%q (required: Shared)", tenancy)
		}
		if os != "Linux" {
			return nil, fmt.Sprintf("operatingSystem=%q (required: Linux)", os)
		}
	}

	// Shared filters for compute/DB/Cache
	if (isCompute || isDatabase || isCache) && preInstalledSw != "" && preInstalledSw != "NA" {
		return nil, fmt.Sprintf("preInstalledSw=%q (required: NA or empty)", preInstalledSw)
	}

	// -------------------------------------------------------------------------
	// RULE 8: Must have OnDemand terms
	// -------------------------------------------------------------------------
	if len(record.Terms) == 0 {
		return nil, "no OnDemand terms found"
	}

	// -------------------------------------------------------------------------
	// RULE 9: Find valid price dimension
	// -------------------------------------------------------------------------
	var bestPrice float64
	var bestEffectiveDate time.Time
	var bestUnit string
	var foundValidDimension bool

	for _, term := range record.Terms {
		effectiveDate, err := parseAWSDate(term.EffectiveDate)
		if err != nil {
			continue
		}

		for _, dim := range term.PriceDimensions {
			u := dim.Unit
			// hourly: Hrs, Quantity, and service-specific hour variants
			isHourlyUnit := u == "Hrs" || u == "Quantity" ||
				u == "hours" || u == "Hours" || // AWS Fargate uses lowercase "hours"
				strings.HasSuffix(u, "-Hrs") || strings.HasSuffix(u, "-Hours") ||
				u == "vCPU-Hours" || u == "DPU-Hour" || u == "Node-Hrs" || u == "ACU-Hrs"
			// usage-based: requests, data, events
			isUsageUnit := u == "Request" || u == "Requests" || u == "gb-second" ||
				strings.Contains(u, "GB-Seconds") || u == "GB" ||
				strings.Contains(u, "Events") || strings.Contains(u, "Messages") ||
				strings.Contains(u, "IOPS") || u == "WCU" || u == "RCU"
			// monthly: GB-Mo, IOPS-Mo, per-month storage units
			isMonthlyUnit := strings.Contains(u, "-Mo") || strings.Contains(u, "Month") ||
				u == "Secret-Hrs" // SecretsManager bills per secret per month via hourly

			switch billingModel {
			case "hourly":
				if !isHourlyUnit {
					continue
				}
			case "usage-based":
				if !isUsageUnit {
					continue
				}
			case "monthly":
				if !isMonthlyUnit && !isHourlyUnit { // some monthly resources also have hourly dimensions
					continue
				}
			}

			desc := strings.ToLower(dim.Description)
			// For compute/DB/cache: require "on demand" marker to exclude reserved capacity
			// Fargate is excluded: its description ("AWS Fargate - vCPU - …") has no
			// "on demand" marker, but Fargate has no reserved/spot variants in this file.
			needsOnDemandTag := (isCompute || isDatabase || isCache || isCacheExtended ||
				isServerlessDB || isContainerCompute || isMLCompute) && !isFargate
			if needsOnDemandTag {
				if !strings.Contains(desc, "on demand") && !strings.Contains(desc, "ondemand") {
					continue
				}
			} else {
				// For storage/network/analytics/serverless: just block explicit reserved-instance pricing
				if strings.Contains(desc, "reserved instance") {
					continue
				}
			}
			usdStr, ok := dim.PricePerUnit["USD"]
			if !ok || usdStr == "" {
				continue
			}

			price, err := strconv.ParseFloat(usdStr, 64)
			if err != nil || price <= 0 {
				continue
			}

			if !foundValidDimension || effectiveDate.After(bestEffectiveDate) {
				bestPrice = price
				bestEffectiveDate = effectiveDate
				bestUnit = u
				foundValidDimension = true
			}
		}
	}

	if !foundValidDimension {
		return nil, "no valid OnDemand priceDimension found"
	}

	// -------------------------------------------------------------------------
	// PASSED ALL ELIGIBILITY FILTERS - CREATE CANDIDATE
	// -------------------------------------------------------------------------
	candidate := &PriceCandidate{
		CanonicalKey: CanonicalKey{
			Provider:     "aws",
			Region:       regionCode,
			Service:      service,
			ResourceType: resourceType,
			InstanceType: instanceType,
			BillingModel: billingModel,
			OS:           strings.ToLower(os), // Normalize: AWS raw data returns "Linux", standardize to "linux"
		},
		UnitPrice:     bestPrice,
		Unit:          bestUnit,
		EffectiveDate: bestEffectiveDate,
		Currency:      "USD",
		SourceSKU:     record.Product.SKU,
		SourceAttributes: map[string]any{
			"aws_sku":             record.Product.SKU,
			"product_family":      family,
			"location":            location,
			"instance_type":       instanceType,
			"tenancy":             tenancy,
			"operating_system":    os,
			"pre_installed_sw":    preInstalledSw,
			"capacity_status":     capacityStatus,
			"vcpu":                getStr("vcpu"),
			"memory":              getStr("memory"),
			"storage":             getStr("storage"),
			"network_performance": getStr("networkPerformance"),
		},
	}

	return candidate, ""
}

// ProcessAWSRecords processes a batch of AWS product+terms through Phase A.
// Returns all candidates that passed eligibility plus statistics.
func ProcessAWSRecords(records []AWSProductWithTerms, targetRegion string) EligibilityResult {
	result := EligibilityResult{
		Candidates: make([]PriceCandidate, 0),
		Errors:     make([]string, 0),
	}

	for _, record := range records {
		candidate, _ := FilterAWSRecord(record, targetRegion)
		if candidate != nil {
			result.Candidates = append(result.Candidates, *candidate)
		} else {
			result.Rejected++
		}
	}

	return result
}

// parseAWSDate parses AWS date format (ISO 8601).
func parseAWSDate(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, fmt.Errorf("empty date")
	}
	formats := []string{
		time.RFC3339,
		"2006-01-02T15:04:05Z",
		"2006-01-02T15:04:05.000Z",
	}
	for _, format := range formats {
		if t, err := time.Parse(format, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized format: %s", s)
}

// awsLocationToRegionCode maps AWS location display names to region codes.
var awsLocationMap = map[string]string{
	"US East (N. Virginia)":     "us-east-1",
	"US East (Ohio)":            "us-east-2",
	"US West (N. California)":   "us-west-1",
	"US West (Oregon)":          "us-west-2",
	"Asia Pacific (Mumbai)":     "ap-south-1",
	"Asia Pacific (Singapore)":  "ap-southeast-1",
	"Asia Pacific (Sydney)":     "ap-southeast-2",
	"Asia Pacific (Tokyo)":      "ap-northeast-1",
	"Asia Pacific (Seoul)":      "ap-northeast-2",
	"Asia Pacific (Osaka)":      "ap-northeast-3",
	"Asia Pacific (Hong Kong)":  "ap-east-1",
	"Asia Pacific (Jakarta)":    "ap-southeast-3",
	"Europe (Ireland)":          "eu-west-1",
	"Europe (Frankfurt)":        "eu-central-1",
	"Europe (London)":           "eu-west-2",
	"Europe (Paris)":            "eu-west-3",
	"Europe (Stockholm)":        "eu-north-1",
	"Europe (Milan)":            "eu-south-1",
	"Europe (Zurich)":           "eu-central-2",
	"Europe (Spain)":            "eu-south-2",
	"Canada (Central)":          "ca-central-1",
	"South America (Sao Paulo)": "sa-east-1",
	"Middle East (Bahrain)":     "me-south-1",
	"Middle East (UAE)":         "me-central-1",
	"Africa (Cape Town)":        "af-south-1",
}

func AWSRegionMapping(location string) string {
	if code, ok := awsLocationMap[location]; ok {
		return code
	}
	return location // Return as-is if not found (allows pass-through)
}
