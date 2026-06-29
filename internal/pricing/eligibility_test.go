package pricing

import (
	"testing"
	"time"
)

// =============================================================================
// AZURE EXAMPLE WALKTHROUGH
// =============================================================================
//
// Scenario: User requests price for D16s_v5 in East US 2
//
// Azure API returns these 4 records for D16s_v5:
//
// | meterId | armSkuName        | type               | unitOfMeasure | retailPrice | skuName           |
// |---------|-------------------|--------------------| --------------|-------------|-------------------|
// | m001    | Standard_D16s_v5  | Consumption        | 1 Hour        | 1.504       | D16s v5           |
// | m002    | Standard_D16s_v5  | DevTestConsumption | 1 Hour        | 0.768       | D16s v5           |
// | m003    | Standard_D16s_v5  | Consumption        | 1 Hour        | 1.216       | D16s v5 Spot      |
// | m004    | Standard_D16s_v5  | Reservation        | 1 Hour        | 0.912       | D16s v5           |
//
// PHASE A PROCESSING:
//
// Record m001:
//   ✓ serviceFamily = "Compute"
//   ✓ serviceName = "Virtual Machines"
//   ✓ type = "Consumption"          <- PASSES intent filter
//   ✓ unitOfMeasure = "1 Hour"
//   ✓ No Spot/Low Priority in name
//   → ELIGIBLE: Creates PriceCandidate(armSkuName=Standard_D16s_v5, price=1.504)
//
// Record m002:
//   ✓ serviceFamily = "Compute"
//   ✓ serviceName = "Virtual Machines"
//   ✗ type = "DevTestConsumption"   <- FAILS intent filter (not Consumption)
//   → REJECTED: Intent mismatch
//
// Record m003:
//   ✓ serviceFamily = "Compute"
//   ✓ serviceName = "Virtual Machines"
//   ✓ type = "Consumption"
//   ✓ unitOfMeasure = "1 Hour"
//   ✗ skuName contains "Spot"       <- FAILS Spot exclusion
//   → REJECTED: Spot pricing excluded
//
// Record m004:
//   ✓ serviceFamily = "Compute"
//   ✓ serviceName = "Virtual Machines"
//   ✗ type = "Reservation"          <- FAILS intent filter (not Consumption)
//   → REJECTED: Intent mismatch
//
// RESULT: Only m001 passes → PriceCandidate with price $1.504/hour
//
// KEY INSIGHT: We don't pick the lowest price. We filter by INTENT first,
// and only m001 matches Production/OnDemand/Shared/Linux intent.
// =============================================================================

func TestAzureExampleWalkthrough(t *testing.T) {
	now := time.Date(2024, 6, 15, 12, 0, 0, 0, time.UTC)
	targetRegion := "eastus2"

	// Simulate the 4 Azure records from the walkthrough
	records := []AzureRawRecord{
		// m001: Standard Consumption (SHOULD PASS)
		{
			MeterId:            "m001",
			ArmSkuName:         "Standard_D16s_v5",
			ArmRegionName:      "eastus2",
			ServiceFamily:      "Compute",
			ServiceName:        "Virtual Machines",
			Type:               "Consumption",
			UnitOfMeasure:      "1 Hour",
			RetailPrice:        1.504,
			SkuName:            "D16s v5",
			MeterName:          "D16s v5",
			ProductName:        "Virtual Machines D Series",
			CurrencyCode:       "USD",
			EffectiveStartDate: "2024-01-01T00:00:00Z",
		},
		// m002: DevTest (SHOULD FAIL - wrong type)
		{
			MeterId:            "m002",
			ArmSkuName:         "Standard_D16s_v5",
			ArmRegionName:      "eastus2",
			ServiceFamily:      "Compute",
			ServiceName:        "Virtual Machines",
			Type:               "DevTestConsumption", // FAILS
			UnitOfMeasure:      "1 Hour",
			RetailPrice:        0.768,
			SkuName:            "D16s v5",
			MeterName:          "D16s v5",
			ProductName:        "Virtual Machines D Series",
			CurrencyCode:       "USD",
			EffectiveStartDate: "2024-01-01T00:00:00Z",
		},
		// m003: Spot (SHOULD FAIL - Spot in name)
		{
			MeterId:            "m003",
			ArmSkuName:         "Standard_D16s_v5",
			ArmRegionName:      "eastus2",
			ServiceFamily:      "Compute",
			ServiceName:        "Virtual Machines",
			Type:               "Consumption",
			UnitOfMeasure:      "1 Hour",
			RetailPrice:        1.216,
			SkuName:            "D16s v5 Spot", // FAILS
			MeterName:          "D16s v5 Spot",
			ProductName:        "Virtual Machines D Series",
			CurrencyCode:       "USD",
			EffectiveStartDate: "2024-01-01T00:00:00Z",
		},
		// m004: Reservation (SHOULD FAIL - wrong type)
		{
			MeterId:            "m004",
			ArmSkuName:         "Standard_D16s_v5",
			ArmRegionName:      "eastus2",
			ServiceFamily:      "Compute",
			ServiceName:        "Virtual Machines",
			Type:               "Reservation", // FAILS
			UnitOfMeasure:      "1 Hour",
			RetailPrice:        0.912,
			SkuName:            "D16s v5",
			MeterName:          "D16s v5",
			ProductName:        "Virtual Machines D Series",
			CurrencyCode:       "USD",
			EffectiveStartDate: "2024-01-01T00:00:00Z",
		},
	}

	result := ProcessAzureRecords(records, targetRegion, now)

	// Verify results
	if len(result.Candidates) != 1 {
		t.Errorf("Expected 1 candidate, got %d", len(result.Candidates))
	}

	if result.Rejected != 3 {
		t.Errorf("Expected 3 rejected, got %d", result.Rejected)
	}

	if len(result.Candidates) > 0 {
		candidate := result.Candidates[0]

		// Verify canonical key
		if candidate.InstanceType != "Standard_D16s_v5" {
			t.Errorf("Expected InstanceType=Standard_D16s_v5, got %s", candidate.InstanceType)
		}

		// Verify price is the Consumption price, not DevTest or Spot
		if candidate.UnitPrice != 1.504 {
			t.Errorf("Expected UnitPrice=1.504, got %f", candidate.UnitPrice)
		}

		// Verify OS is Linux (from intent, not data)
		if candidate.OS != "linux" {
			t.Errorf("Expected OS=linux, got %s", candidate.OS)
		}

		t.Logf("✓ Azure walkthrough passed: Canonical key = %s, Price = $%.3f/hour",
			candidate.CanonicalKey.String(), candidate.UnitPrice)
	}
}

// =============================================================================
// AWS EXAMPLE WALKTHROUGH
// =============================================================================
//
// Scenario: User requests price for m7g.2xlarge in ap-south-1 (Mumbai)
//
// AWS pricing JSON contains:
//
// products["ABC123"]:
//   sku: "ABC123"
//   productFamily: "Compute Instance"
//   attributes:
//     location: "Asia Pacific (Mumbai)"
//     instanceType: "m7g.2xlarge"
//     tenancy: "Shared"
//     operatingSystem: "Linux"
//     preInstalledSw: "NA"
//     capacitystatus: "Used"
//     vcpu: "8"
//     memory: "32 GiB"
//
// terms.OnDemand["ABC123"]["ABC123.JRTCKXETXF"]:
//   effectiveDate: "2024-05-01T00:00:00Z"
//   priceDimensions:
//     "ABC123.JRTCKXETXF.6YS6EN2CT7":
//       unit: "Hrs"
//       description: "Linux/UNIX (Amazon VPC), m7g.2xlarge reserved instance applied"
//       pricePerUnit: {"USD": "0.00"}  <- Zero price, should skip
//
//     "ABC123.JRTCKXETXF.8VCNFR3P4N":
//       unit: "Hrs"
//       description: "$0.2816 per On Demand Linux m7g.2xlarge Instance Hour"
//       pricePerUnit: {"USD": "0.2816"}  <- Valid!
//
// PHASE A PROCESSING:
//
// Product ABC123:
//   ✓ location = "Asia Pacific (Mumbai)" -> region = "ap-south-1"
//   ✓ tenancy = "Shared"
//   ✓ operatingSystem = "Linux"
//   ✓ preInstalledSw = "NA"
//   ✓ capacitystatus = "Used"
//   ✓ instanceType = "m7g.2xlarge"
//   ✓ productFamily = "Compute Instance"
//
// priceDimension "6YS6EN2CT7":
//   ✓ unit = "Hrs"
//   ✗ pricePerUnit.USD = "0.00"      <- FAILS: price must be > 0
//   → SKIPPED
//
// priceDimension "8VCNFR3P4N":
//   ✓ unit = "Hrs"
//   ✓ description contains "On Demand"
//   ✓ pricePerUnit.USD = "0.2816" > 0
//   → VALID DIMENSION
//
// RESULT: Creates PriceCandidate(instanceType=m7g.2xlarge, price=$0.2816/hour)
// =============================================================================

func TestAWSExampleWalkthrough(t *testing.T) {
	targetRegion := "ap-south-1"

	// Simulate the AWS record from the walkthrough
	record := AWSProductWithTerms{
		Product: AWSRawProduct{
			SKU:           "ABC123",
			ProductFamily: "Compute Instance",
			Attributes: map[string]any{
				"location":           "Asia Pacific (Mumbai)",
				"instanceType":       "m7g.2xlarge",
				"tenancy":            "Shared",
				"operatingSystem":    "Linux",
				"preInstalledSw":     "NA",
				"capacitystatus":     "Used",
				"vcpu":               "8",
				"memory":             "32 GiB",
				"networkPerformance": "Up to 15 Gigabit",
			},
		},
		Terms: []AWSRawTerms{
			{
				OfferTermCode: "ABC123.JRTCKXETXF",
				EffectiveDate: "2024-05-01T00:00:00Z",
				PriceDimensions: map[string]AWSPriceDimension{
					// Zero-priced dimension (reserved instance applied) - should be skipped
					"ABC123.JRTCKXETXF.6YS6EN2CT7": {
						RateCode:     "ABC123.JRTCKXETXF.6YS6EN2CT7",
						Unit:         "Hrs",
						Description:  "Linux/UNIX (Amazon VPC), m7g.2xlarge reserved instance applied",
						PricePerUnit: map[string]string{"USD": "0.00"},
					},
					// Valid On-Demand dimension
					"ABC123.JRTCKXETXF.8VCNFR3P4N": {
						RateCode:     "ABC123.JRTCKXETXF.8VCNFR3P4N",
						Unit:         "Hrs",
						Description:  "$0.2816 per On Demand Linux m7g.2xlarge Instance Hour",
						PricePerUnit: map[string]string{"USD": "0.2816"},
					},
				},
			},
		},
	}

	candidate, reason := FilterAWSRecord(record, targetRegion)

	if candidate == nil {
		t.Fatalf("Expected candidate, got rejection: %s", reason)
	}

	// Verify canonical key
	if candidate.InstanceType != "m7g.2xlarge" {
		t.Errorf("Expected InstanceType=m7g.2xlarge, got %s", candidate.InstanceType)
	}

	if candidate.Region != "ap-south-1" {
		t.Errorf("Expected Region=ap-south-1, got %s", candidate.Region)
	}

	// Verify price is the valid On-Demand price, not zero
	if candidate.UnitPrice != 0.2816 {
		t.Errorf("Expected UnitPrice=0.2816, got %f", candidate.UnitPrice)
	}

	// Verify OS
	if candidate.OS != "linux" {
		t.Errorf("Expected OS=linux, got %s", candidate.OS)
	}

	t.Logf("✓ AWS walkthrough passed: Canonical key = %s, Price = $%.4f/hour",
		candidate.CanonicalKey.String(), candidate.UnitPrice)
}

// =============================================================================
// AWS REJECTION TESTS
// =============================================================================

func TestAWSRejectsWindowsOS(t *testing.T) {
	record := makeValidAWSRecord()
	record.Product.Attributes["operatingSystem"] = "Windows"

	candidate, reason := FilterAWSRecord(record, "us-east-1")

	if candidate != nil {
		t.Error("Expected Windows to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "operatingSystem") {
		t.Errorf("Expected rejection reason to mention operatingSystem, got: %s", reason)
	}
}

func TestAWSRejectsDedicatedTenancy(t *testing.T) {
	record := makeValidAWSRecord()
	record.Product.Attributes["tenancy"] = "Dedicated"

	candidate, reason := FilterAWSRecord(record, "us-east-1")

	if candidate != nil {
		t.Error("Expected Dedicated tenancy to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "tenancy") {
		t.Errorf("Expected rejection reason to mention tenancy, got: %s", reason)
	}
}

func TestAWSRejectsSQLServer(t *testing.T) {
	record := makeValidAWSRecord()
	record.Product.Attributes["preInstalledSw"] = "SQL Std"

	candidate, reason := FilterAWSRecord(record, "us-east-1")

	if candidate != nil {
		t.Error("Expected SQL Server to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "preInstalledSw") {
		t.Errorf("Expected rejection reason to mention preInstalledSw, got: %s", reason)
	}
}

func TestAWSRejectsNonHourlyUnit(t *testing.T) {
	record := makeValidAWSRecord()
	// Change the valid dimension to use wrong unit
	record.Terms[0].PriceDimensions["valid"] = AWSPriceDimension{
		Unit:         "GB",    // Wrong unit
		Description:  "On Demand",
		PricePerUnit: map[string]string{"USD": "0.10"},
	}

	candidate, reason := FilterAWSRecord(record, "us-east-1")

	if candidate != nil {
		t.Error("Expected non-Hrs unit to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "priceDimension") {
		t.Errorf("Expected rejection reason to mention priceDimension, got: %s", reason)
	}
}

// =============================================================================
// AZURE REJECTION TESTS
// =============================================================================

func TestAzureRejectsDevTestConsumption(t *testing.T) {
	record := makeValidAzureRecord()
	record.Type = "DevTestConsumption"

	candidate, reason := FilterAzureRecord(record, "eastus2", time.Now())

	if candidate != nil {
		t.Error("Expected DevTestConsumption to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "type") {
		t.Errorf("Expected rejection reason to mention type, got: %s", reason)
	}
}

func TestAzureRejectsReservation(t *testing.T) {
	record := makeValidAzureRecord()
	record.Type = "Reservation"

	candidate, reason := FilterAzureRecord(record, "eastus2", time.Now())

	if candidate != nil {
		t.Error("Expected Reservation to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "type") {
		t.Errorf("Expected rejection reason to mention type, got: %s", reason)
	}
}

func TestAzureRejectsSpotInSkuName(t *testing.T) {
	record := makeValidAzureRecord()
	record.SkuName = "D16s v5 Spot"

	candidate, reason := FilterAzureRecord(record, "eastus2", time.Now())

	if candidate != nil {
		t.Error("Expected Spot in skuName to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "Spot") {
		t.Errorf("Expected rejection reason to mention Spot, got: %s", reason)
	}
}

func TestAzureRejectsSpotInMeterName(t *testing.T) {
	record := makeValidAzureRecord()
	record.MeterName = "D16s v5 Spot Compute Hours"

	candidate, reason := FilterAzureRecord(record, "eastus2", time.Now())

	if candidate != nil {
		t.Error("Expected Spot in meterName to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "Spot") {
		t.Errorf("Expected rejection reason to mention Spot, got: %s", reason)
	}
}

func TestAzureRejectsLowPriority(t *testing.T) {
	record := makeValidAzureRecord()
	record.SkuName = "D16s v5 Low Priority"

	candidate, reason := FilterAzureRecord(record, "eastus2", time.Now())

	if candidate != nil {
		t.Error("Expected Low Priority to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "Low Priority") {
		t.Errorf("Expected rejection reason to mention Low Priority, got: %s", reason)
	}
}

func TestAzureRejectsWindows(t *testing.T) {
	record := makeValidAzureRecord()
	record.ProductName = "Virtual Machines D Series Windows"

	candidate, reason := FilterAzureRecord(record, "eastus2", time.Now())

	if candidate != nil {
		t.Error("Expected Windows to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "Windows") {
		t.Errorf("Expected rejection reason to mention Windows, got: %s", reason)
	}
}

func TestAzureRejectsNonHourlyUnit(t *testing.T) {
	record := makeValidAzureRecord()
	record.UnitOfMeasure = "1 GB"

	candidate, reason := FilterAzureRecord(record, "eastus2", time.Now())

	if candidate != nil {
		t.Error("Expected non-hourly unit to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "unitOfMeasure") {
		t.Errorf("Expected rejection reason to mention unitOfMeasure, got: %s", reason)
	}
}

func TestAzureRejectsZeroPrice(t *testing.T) {
	record := makeValidAzureRecord()
	record.RetailPrice = 0.0

	candidate, reason := FilterAzureRecord(record, "eastus2", time.Now())

	if candidate != nil {
		t.Error("Expected zero price to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "retailPrice") {
		t.Errorf("Expected rejection reason to mention retailPrice, got: %s", reason)
	}
}

func TestAzureRejectsFutureEffectiveDate(t *testing.T) {
	record := makeValidAzureRecord()
	record.EffectiveStartDate = "2099-01-01T00:00:00Z"

	candidate, reason := FilterAzureRecord(record, "eastus2", time.Now())

	if candidate != nil {
		t.Error("Expected future effective date to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "effectiveStartDate") {
		t.Errorf("Expected rejection reason to mention effectiveStartDate, got: %s", reason)
	}
}

func TestAzureRejectsPastEndDate(t *testing.T) {
	record := makeValidAzureRecord()
	record.EffectiveEndDate = "2020-01-01T00:00:00Z"

	candidate, reason := FilterAzureRecord(record, "eastus2", time.Now())

	if candidate != nil {
		t.Error("Expected past end date to be rejected")
	}
	if reason == "" || !containsIgnoreCase(reason, "effectiveEndDate") {
		t.Errorf("Expected rejection reason to mention effectiveEndDate, got: %s", reason)
	}
}

// =============================================================================
// HELPER FUNCTIONS
// =============================================================================

func makeValidAzureRecord() AzureRawRecord {
	return AzureRawRecord{
		MeterId:            "test-meter-id",
		ArmSkuName:         "Standard_D16s_v5",
		ArmRegionName:      "eastus2",
		ServiceFamily:      "Compute",
		ServiceName:        "Virtual Machines",
		Type:               "Consumption",
		UnitOfMeasure:      "1 Hour",
		RetailPrice:        1.504,
		SkuName:            "D16s v5",
		MeterName:          "D16s v5",
		ProductName:        "Virtual Machines D Series",
		CurrencyCode:       "USD",
		EffectiveStartDate: "2024-01-01T00:00:00Z",
	}
}

func makeValidAWSRecord() AWSProductWithTerms {
	return AWSProductWithTerms{
		Product: AWSRawProduct{
			SKU:           "TEST123",
			ProductFamily: "Compute Instance",
			Attributes: map[string]any{
				"location":        "US East (N. Virginia)",
				"instanceType":    "m5.xlarge",
				"tenancy":         "Shared",
				"operatingSystem": "Linux",
				"preInstalledSw":  "NA",
				"capacitystatus":  "Used",
				"vcpu":            "4",
				"memory":          "16 GiB",
			},
		},
		Terms: []AWSRawTerms{
			{
				OfferTermCode: "TEST123.TERM",
				EffectiveDate: "2024-01-01T00:00:00Z",
				PriceDimensions: map[string]AWSPriceDimension{
					"valid": {
						Unit:         "Hrs",
						Description:  "$0.192 per On Demand Linux m5.xlarge Instance Hour",
						PricePerUnit: map[string]string{"USD": "0.192"},
					},
				},
			},
		},
	}
}

func containsIgnoreCase(s, substr string) bool {
	return len(s) >= len(substr) &&
		(s == substr ||
			len(s) > 0 && len(substr) > 0 &&
				(s[0] == substr[0] || s[0]+32 == substr[0] || s[0] == substr[0]+32) &&
				containsIgnoreCase(s[1:], substr[1:]) ||
			len(s) > 0 && containsIgnoreCase(s[1:], substr))
}

// =============================================================================
// EDGE CASES INTENTIONALLY EXCLUDED IN V1
// =============================================================================
//
// The following scenarios are explicitly NOT handled in the v1 implementation.
// This is intentional to keep the scope focused.
//
// 1. RESERVED INSTANCES / SAVINGS PLANS
//    - AWS: Reserved Instances (1yr, 3yr, All Upfront, Partial Upfront, No Upfront)
//    - Azure: Reserved VM Instances
//    - Why excluded: Requires commitment tracking, amortization logic
//
// 2. SPOT / PREEMPTIBLE PRICING
//    - AWS: Spot Instances (dynamic pricing based on capacity)
//    - Azure: Spot VMs (up to 90% discount, can be evicted)
//    - GCP: Preemptible VMs
//    - Why excluded: Prices fluctuate, requires availability consideration
//
// 3. DEDICATED HOSTS / DEDICATED INSTANCES
//    - AWS: Dedicated Hosts (physical server), Dedicated Instances
//    - Azure: Dedicated Hosts, Isolated VMs
//    - Why excluded: Different pricing model, requires host allocation logic
//
// 4. WINDOWS / RHEL / SUSE / SQL SERVER
//    - OS license costs vary significantly
//    - SQL Server license tiers (Web, Standard, Enterprise)
//    - Why excluded: v1 focuses on Linux-only baseline pricing
//
// 5. BURSTABLE INSTANCES (T-SERIES)
//    - AWS: t3, t3a, t4g with CPU credits
//    - Azure: B-series with credit accumulation
//    - Why excluded: Actual cost depends on usage pattern
//
// 6. AMD / GRAVITON / ARM VARIANTS
//    - Different pricing for same vCPU/memory specs
//    - Why NOT excluded: These ARE included via instanceType/armSkuName
//
// 7. REGIONAL PRICING VARIATIONS
//    - Same instance type, different price per region
//    - Why NOT excluded: This IS handled via region in canonical key
//
// 8. PRICING TIERS / VOLUME DISCOUNTS
//    - AWS: beginRange/endRange in priceDimensions
//    - Azure: tierMinimumUnits
//    - Why excluded: v1 uses base price only
//
// 9. DATA TRANSFER / NETWORK COSTS
//    - Ingress/egress between regions, to internet
//    - Why excluded: Out of scope for compute pricing
//
// 10. STORAGE COSTS (EBS, Managed Disks)
//     - Attached storage pricing
//     - Why excluded: Separate service, separate pricing model
//
// 11. FREE TIER
//     - AWS: 750 hours/month of t2.micro
//     - Azure: 750 hours/month of B1S
//     - Why excluded: Zero-priced records are filtered out
//
// 12. CAPACITY RESERVATIONS
//     - AWS: On-Demand Capacity Reservations
//     - Azure: Capacity Reservations
//     - Why excluded: Requires capacity management
//
// 13. HYBRID BENEFIT (Azure)
//     - Use existing Windows Server licenses
//     - Why excluded: Requires license tracking
//
// 14. ENTERPRISE AGREEMENTS / NEGOTIATED PRICING
//     - Custom discounts not in public pricing APIs
//     - Why excluded: Not available via public APIs
//
// 15. CURRENCY CONVERSION
//     - Non-USD currencies
//     - Why excluded: v1 is USD-only
//
// =============================================================================
