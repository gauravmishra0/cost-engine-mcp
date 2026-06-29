package handlers

// resolve_direct.go — /v1/cost/resolve-direct endpoint.
//
// Accepts architecture nodes with source_service (cloud-native name) + instance_type
// and returns per-node cost breakdowns. Unlike /cost/resolve, this endpoint:
//   - Takes source_service ("AmazonEC2", "Cloud SQL", etc.) rather than internal
//     service/resource_type keys.
//   - Handles Fargate/Container Apps/Cloud Run bifurcated pricing (vCPU-hour + GB-hour).
//   - Processes a batch of nodes keyed by node_id + option_id.
//   - Returns per-node resolutions with error details rather than failing the whole batch.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/cost-engine/cost-engine/internal/database"
	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/cost-engine/cost-engine/internal/pricing"
	"github.com/gin-gonic/gin"
)

// DirectResolveHandler handles /v1/cost/resolve-direct requests.
type DirectResolveHandler struct {
	repo *database.Repository
	log  *logger.Logger
}

// NewDirectResolveHandler creates a new handler.
func NewDirectResolveHandler(repo *database.Repository, log *logger.Logger) *DirectResolveHandler {
	return &DirectResolveHandler{repo: repo, log: log}
}

// DirectNode is a single node in the resolve-direct request.
// source_service is the cloud-native billing service name, e.g. "AmazonEC2",
// "Virtual Machines", "Cloud SQL". instance_type is the SKU, e.g. "t3.medium",
// "Standard_D2s_v3", "db-custom-2-4096". For container services (Fargate, Container Apps,
// Cloud Run), instance_type may be empty; cpu_vcpu and memory_gb are read from Config.
type DirectNode struct {
	NodeID        string                 `json:"node_id"`
	OptionID      string                 `json:"option_id"`
	Provider      string                 `json:"provider"`
	Region        string                 `json:"region"`
	SourceService string                 `json:"source_service"`
	InstanceType  string                 `json:"instance_type"`
	Quantity      int                    `json:"quantity"`
	Hours         float64                `json:"hours"`
	OS            string                 `json:"os"`
	Engine        string                 `json:"engine"`
	Tier          string                 `json:"tier"`
	Config        map[string]interface{} `json:"config"`
}

// DirectResolveRequest is the JSON request body for /v1/cost/resolve-direct.
type DirectResolveRequest struct {
	Nodes []DirectNode `json:"nodes" binding:"required,gt=0"`
}

// DirectResolution is a single resolution result (ok or error) for one node.
type DirectResolution struct {
	NodeID   string         `json:"node_id"`
	OptionID string         `json:"option_id"`
	Status   string         `json:"status"` // "ok" | "error"
	Result   *DirectResult  `json:"result,omitempty"`
	Error    *DirectError   `json:"error,omitempty"`
}

// DirectResult contains the computed cost for a successfully resolved node.
type DirectResult struct {
	Provider      string  `json:"provider"`
	Region        string  `json:"region"`
	SourceService string  `json:"source_service"`
	InstanceType  string  `json:"instance_type"`
	UnitPrice     float64 `json:"unit_price"`
	Unit          string  `json:"unit"`
	Hours         float64 `json:"hours"`
	Quantity      int     `json:"quantity"`
	CostPerUnit   float64 `json:"cost_per_unit"`
	TotalCost     float64 `json:"total_cost"`
	Currency      string  `json:"currency"`
	EffectiveDate string  `json:"effective_date"`
	BillingModel  string  `json:"billing_model"`

	// Bifurcation: non-nil for Fargate / Cloud Run / Container Apps that have
	// separate vCPU-hour and memory-hour pricing.
	Bifurcation []BifurcationLine `json:"bifurcation,omitempty"`
}

// BifurcationLine is one component of a multi-part price (e.g. vCPU-hour).
type BifurcationLine struct {
	Label     string  `json:"label"`
	Unit      string  `json:"unit"`
	UnitPrice float64 `json:"unit_price"`
	Quantity  float64 `json:"quantity"`
	Hours     float64 `json:"hours"`
	SubTotal  float64 `json:"sub_total"`
}

// DirectError describes why a node could not be priced.
type DirectError struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

// DirectResolveResponse wraps all per-node resolutions.
type DirectResolveResponse struct {
	Resolutions []DirectResolution `json:"resolutions"`
}

// serviceInfo maps a source_service name to the internal DB keys.
type serviceInfo struct {
	Service      string
	ResourceType string
	BillingModel string
}

// sourceServiceMap maps cloud-native source_service strings to (service, resource_type, billing_model)
// stored in the prices table by the ingestion pipeline.
//
// HOW THESE VALUES ARE DETERMINED (per ingestion eligibility filters):
//
//  AWS  (eligibility.go lines 456-554):
//    - EC2/ECS/EKS compute families → compute/vm or compute/container
//    - Lambda                        → serverless/lambda
//    - RDS/Neptune/DocDB/etc.        → database/db-instance
//    - ElastiCache                   → cache/cache-instance
//    - S3/EFS/ECR/FSx                → storage/storage
//    - ELB                           → network/load-balancer  (isLoadBalancer family)
//    - SQS/SNS/EventBridge           → messaging/messaging
//    - Secrets Manager               → security/secret
//
//  Azure (eligibility.go lines 127-265):
//    - Virtual Machines              → compute/vm
//    - Azure DB for PostgreSQL/MySQL → database/sql-db  (NOT db-instance)
//    - Azure SQL Database            → database/sql-db
//    - Functions (Compute family)    → serverless/function
//    - Storage (family)              → storage/storage-account  (NOT storage)
//    - Azure Cosmos DB               → database/nosql
//    - EVERYTHING ELSE               → other/other
//      (App Service, Container Apps, Service Bus, Redis, APIM, App Gateway, AKS mgmt…
//       all stored under other/other — resolved via instance_type-only fallback query)
//
//  GCP  (gcp_eligibility.go lines 86-108):
//    - Compute Engine (resourceFamily=Compute) → compute/vm
//    - Cloud SQL                              → cloudsql/generic
//    - Cloud Storage                          → cloudstorage/generic
//    - Cloud Pub/Sub                          → cloudpub/sub/generic (or similar)
//    - All other GCP services                 → lowercase(displayName)/generic
//      (resolved via instance_type-only fallback query)
var sourceServiceMap = map[string]serviceInfo{
	// ── AWS ──────────────────────────────────────────────────────────────────
	"AmazonEC2":                         {Service: "compute",    ResourceType: "vm",              BillingModel: "hourly"},
	"AmazonECS":                         {Service: "compute",    ResourceType: "container",        BillingModel: "hourly"},
	"AWSLambda":                         {Service: "serverless", ResourceType: "lambda",           BillingModel: "usage-based"},
	"AmazonRDS":                         {Service: "database",   ResourceType: "db-instance",      BillingModel: "hourly"},
	"AmazonElastiCache":                 {Service: "cache",      ResourceType: "cache-instance",   BillingModel: "hourly"},
	"AmazonDynamoDB":                    {Service: "database",   ResourceType: "nosql",            BillingModel: "usage-based"},
	"AmazonS3":                          {Service: "storage",    ResourceType: "storage",          BillingModel: "hourly"},
	"AmazonEFS":                         {Service: "storage",    ResourceType: "storage",          BillingModel: "hourly"},
	"AmazonECR":                         {Service: "storage",    ResourceType: "storage",          BillingModel: "hourly"},
	"AWSELB":                            {Service: "network",    ResourceType: "load-balancer",    BillingModel: "hourly"},
	"AmazonApiGateway":                  {Service: "network",    ResourceType: "api-gateway",      BillingModel: "hourly"},
	"AWSQueueService":                   {Service: "messaging",  ResourceType: "messaging",        BillingModel: "usage-based"},
	"AmazonSNS":                         {Service: "messaging",  ResourceType: "messaging",        BillingModel: "usage-based"},
	"AWSEvents":                         {Service: "messaging",  ResourceType: "messaging",        BillingModel: "usage-based"},
	"AmazonCloudWatch":                  {Service: "monitoring", ResourceType: "monitoring",       BillingModel: "hourly"},
	"AWSSecretsManager":                 {Service: "security",   ResourceType: "secret",           BillingModel: "hourly"},
	"AmazonKinesis":                     {Service: "analytics",  ResourceType: "analytics",        BillingModel: "hourly"},
	"AmazonMSK":                         {Service: "analytics",  ResourceType: "analytics",        BillingModel: "hourly"},
	"AmazonAthena":                      {Service: "analytics",  ResourceType: "analytics",        BillingModel: "usage-based"},
	"AmazonNeptune":                     {Service: "database",   ResourceType: "db-instance",      BillingModel: "hourly"},
	"AmazonDocDB":                       {Service: "database",   ResourceType: "db-instance",      BillingModel: "hourly"},
	"AmazonOpenSearchService":           {Service: "database",   ResourceType: "db-instance",      BillingModel: "hourly"},
	"AmazonRedshift":                    {Service: "database",   ResourceType: "db-instance",      BillingModel: "hourly"},
	"AmazonFSx":                         {Service: "storage",    ResourceType: "storage",          BillingModel: "hourly"},
	"AmazonCloudFront":                  {Service: "network",    ResourceType: "network",          BillingModel: "hourly"},
	"AmazonRoute53":                     {Service: "network",    ResourceType: "network",          BillingModel: "hourly"},
	"AmazonVPC":                         {Service: "network",    ResourceType: "network",          BillingModel: "hourly"},
	"AWSWAF":                            {Service: "security",   ResourceType: "security",         BillingModel: "hourly"},

	// ── Azure ─────────────────────────────────────────────────────────────────
	// FilterAzureRecord groups:
	//   compute/vm        → Virtual Machines (only VM SKUs hit this path)
	//   database/sql-db   → Azure DB for PostgreSQL/MySQL/SQL (contains "SQL" or "Database")
	//   database/nosql    → Azure Cosmos DB
	//   serverless/function → Functions (family=Compute, service=Functions)
	//   storage/storage-account → Storage family
	//   other/other       → everything else (App Service, Container Apps, Service Bus,
	//                        Redis, APIM, App Gateway, Key Vault, Event Hubs…)
	//                        — these are resolved via instance_type-only fallback query.
	"Virtual Machines":                  {Service: "compute",    ResourceType: "vm",              BillingModel: "hourly"},
	"Azure Kubernetes Service":          {Service: "compute",    ResourceType: "vm",              BillingModel: "hourly"},
	"Functions":                         {Service: "serverless", ResourceType: "function",         BillingModel: "usage-based"},
	// Azure DB: stored as sql-db (NOT db-instance) by eligibility filter
	"Azure Database for PostgreSQL":     {Service: "database",   ResourceType: "sql-db",           BillingModel: "hourly"},
	"Azure Database for MySQL":          {Service: "database",   ResourceType: "sql-db",           BillingModel: "hourly"},
	"Azure Database for MariaDB":        {Service: "database",   ResourceType: "sql-db",           BillingModel: "hourly"},
	"Azure SQL Database":                {Service: "database",   ResourceType: "sql-db",           BillingModel: "hourly"},
	"Azure Cosmos DB":                   {Service: "database",   ResourceType: "nosql",            BillingModel: "hourly"},
	"Azure Synapse Analytics":           {Service: "database",   ResourceType: "sql-db",           BillingModel: "hourly"},
	// Azure Storage: stored as storage-account (NOT storage) by eligibility filter
	"Storage":                           {Service: "storage",    ResourceType: "storage-account",  BillingModel: "usage-based"},
	"Azure Files":                       {Service: "storage",    ResourceType: "storage-account",  BillingModel: "usage-based"},
	"Container Registry":                {Service: "storage",    ResourceType: "storage-account",  BillingModel: "usage-based"},
	// Azure "other/other" services — primary lookup will miss; fallback by instance_type handles.
	// We map them to (other, other) so the primary query tries the right bucket.
	"Container Apps":                    {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},
	"App Service":                       {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},
	"Service Bus":                       {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},
	"Azure Cache for Redis":             {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},
	"Application Gateway":               {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},
	"API Management":                    {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},
	"Key Vault":                         {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},
	"Load Balancer":                     {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},
	"Azure Front Door":                  {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},
	"Azure DNS":                         {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},
	"Logic Apps":                        {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},
	"Data Factory":                      {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},
	"Event Hubs":                        {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},
	"Event Grid":                        {Service: "other",      ResourceType: "other",            BillingModel: "hourly"},

	// ── GCP ───────────────────────────────────────────────────────────────────
	// FilterGCPRecord groups:
	//   compute/vm        → Compute Engine (resourceFamily=Compute)
	//   cloudsql/generic  → Cloud SQL  (lowercase displayName, no spaces)
	//   cloudstorage/generic → Cloud Storage
	//   cloud pub/sub...  → varies; all resolved via instance_type-only fallback
	// GCP Compute Engine: resource_type="vm", billing_model="hourly"
	"Compute Engine":                    {Service: "compute",    ResourceType: "vm",              BillingModel: "hourly"},
	// GCP Cloud SQL: stored as cloudsql/generic (NOT database/db-instance)
	"Cloud SQL":                         {Service: "cloudsql",   ResourceType: "generic",          BillingModel: "hourly"},
	// GCP Cloud Storage: stored as cloudstorage/generic (NOT storage/storage)
	"Cloud Storage":                     {Service: "cloudstorage", ResourceType: "generic",        BillingModel: "usage-based"},
	// All other GCP services: stored under their lowercase display name + generic
	// — resolved via instance_type-only fallback query.
	"Cloud Run":                         {Service: "cloudrun",   ResourceType: "generic",          BillingModel: "hourly"},
	"Cloud Run Functions":               {Service: "cloudfunctions", ResourceType: "generic",      BillingModel: "usage-based"},
	"App Engine":                        {Service: "appengine",  ResourceType: "generic",          BillingModel: "hourly"},
	"Cloud Pub/Sub":                     {Service: "cloudpub/sub", ResourceType: "generic",        BillingModel: "usage-based"},
	"Cloud Memorystore for Redis":       {Service: "cloudmemorystore", ResourceType: "generic",    BillingModel: "hourly"},
	"Networking":                        {Service: "networking", ResourceType: "generic",          BillingModel: "hourly"},
	"Cloud Load Balancing":              {Service: "cloudloadbalancing", ResourceType: "generic",  BillingModel: "hourly"},
	"Apigee":                            {Service: "apigee",     ResourceType: "generic",          BillingModel: "hourly"},
	"Secret Manager":                    {Service: "secretmanager", ResourceType: "generic",       BillingModel: "hourly"},
	"Cloud Key Management Service (KMS)": {Service: "cloudkeymanagementservice", ResourceType: "generic", BillingModel: "hourly"},
	"Cloud Key Management Service":      {Service: "cloudkeymanagementservice", ResourceType: "generic", BillingModel: "hourly"},
	"Cloud DNS":                         {Service: "clouddns",   ResourceType: "generic",          BillingModel: "hourly"},
	"BigQuery":                          {Service: "bigquery",   ResourceType: "generic",          BillingModel: "usage-based"},
	"AlloyDB":                           {Service: "alloydb",    ResourceType: "generic",          BillingModel: "hourly"},
	"Cloud Spanner":                     {Service: "cloudspanner", ResourceType: "generic",        BillingModel: "hourly"},
	"Cloud Bigtable":                    {Service: "cloudbigtable", ResourceType: "generic",       BillingModel: "hourly"},
	"Cloud Firestore":                   {Service: "cloudfirestore", ResourceType: "generic",      BillingModel: "hourly"},
	"Artifact Registry":                 {Service: "storage",    ResourceType: "storage",          BillingModel: "hourly"},
	"Cloud Filestore":                   {Service: "storage",    ResourceType: "storage",          BillingModel: "hourly"},
	"Cloud Monitoring":                  {Service: "monitoring", ResourceType: "monitoring",       BillingModel: "hourly"},
	"Cloud Speech API":                  {Service: "ai",         ResourceType: "ai",               BillingModel: "usage-based"},
	"Cloud Text-to-Speech API":          {Service: "ai",         ResourceType: "ai",               BillingModel: "usage-based"},
	"Cloud Natural Language":            {Service: "ai",         ResourceType: "ai",               BillingModel: "usage-based"},
	"Cloud Vision API":                  {Service: "ai",         ResourceType: "ai",               BillingModel: "usage-based"},
	"Cloud Translation API":             {Service: "ai",         ResourceType: "ai",               BillingModel: "usage-based"},
}

// containerServices identifies source_services that use vCPU + memory bifurcated pricing
// with separate cpu/mem DB entries. instance_type is empty; cost = cpu_vcpu×cpu_price + mem_gb×mem_price.
var containerServices = map[string]bool{
	"AmazonECS":       true, // Fargate: AmazonECS → "AWS-Fargate" cpu+mem split
	"Container Apps":  true, // Azure Container Apps: "Consumption" cpu+mem split
	"Cloud Run":       true, // GCP Cloud Run: "cpu-second"/"memory-second" split
}

// gcpBifurcatedServices uses CPU-key + RAM-key DB entries (not container-style empty instance_type).
// instance_type IS provided; it's the family-type prefix (e.g. "e2-standard").
// We append "-cpu" and "-ram" to look up each resource separately.
var gcpBifurcatedServices = map[string]bool{
	"Compute Engine": true, // GCP GCE/GKE: e.g. "e2-standard-cpu" + "e2-standard-ram"
	"Cloud SQL":      true, // GCP Cloud SQL: e.g. "db-custom-cpu" + "db-custom-ram"
}

// Handle godoc
// @Summary Resolve cost for architecture nodes using source_service
// @Description Resolves per-node costs for a batch of architecture nodes.
// @Description Accepts source_service (cloud-native name) + instance_type per node.
// @Description Handles Fargate/Container Apps/Cloud Run bifurcated pricing automatically.
// @Tags cost
// @Accept json
// @Produce json
// @Param request body DirectResolveRequest true "Batch of architecture nodes to price"
// @Success 200 {object} DirectResolveResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /cost/resolve-direct [post]
func (h *DirectResolveHandler) Handle(c *gin.Context) {
	ctx := context.Background()

	var req DirectResolveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Error:   "invalid_request",
			Message: fmt.Sprintf("Invalid request body: %v", err),
		})
		return
	}

	h.log.InfoContext(ctx, "direct.resolve.start", slog.Int("node_count", len(req.Nodes)))

	store := database.NewPriceCandidateStore(h.repo)
	selector := pricing.NewSelector(store)

	resolutions := make([]DirectResolution, 0, len(req.Nodes))

	for _, node := range req.Nodes {
		res := h.resolveNode(ctx, selector, node)
		resolutions = append(resolutions, res)
	}

	ok, errs := 0, 0
	for _, r := range resolutions {
		if r.Status == "ok" {
			ok++
		} else {
			errs++
		}
	}
	h.log.InfoContext(ctx, "direct.resolve.complete", slog.Int("ok", ok), slog.Int("errors", errs))

	c.JSON(http.StatusOK, DirectResolveResponse{Resolutions: resolutions})
}

func (h *DirectResolveHandler) resolveNode(ctx context.Context, selector *pricing.Selector, node DirectNode) DirectResolution {
	errRes := func(code, msg string) DirectResolution {
		return DirectResolution{
			NodeID:   node.NodeID,
			OptionID: node.OptionID,
			Status:   "error",
			Error:    &DirectError{Code: code, Message: msg},
		}
	}

	if node.SourceService == "" {
		return errRes("missing_source_service", "source_service is required")
	}
	info, ok := sourceServiceMap[node.SourceService]
	if !ok {
		// Attempt case-insensitive lookup as fallback
		ssLower := strings.ToLower(node.SourceService)
		for k, v := range sourceServiceMap {
			if strings.ToLower(k) == ssLower {
				info = v
				ok = true
				break
			}
		}
		if !ok {
			return errRes("unknown_source_service",
				fmt.Sprintf("source_service %q not in mapping table", node.SourceService))
		}
	}

	qty := node.Quantity
	if qty <= 0 {
		qty = 1
	}
	hours := node.Hours
	if hours <= 0 {
		hours = 730.0
	}

	// Container services (Fargate, Container Apps, Cloud Run): bifurcated vCPU+memory pricing.
	if containerServices[node.SourceService] && node.InstanceType == "" {
		return h.resolveContainer(ctx, node, info, qty, hours)
	}

	// GCP Compute Engine and Cloud SQL: bifurcated CPU+RAM pricing stored as
	// "{prefix}-cpu" and "{prefix}-ram" keys (e.g. "e2-standard-cpu", "db-custom-cpu").
	// instance_type from catalog is the prefix (e.g. "e2-standard-2" → strip number → "e2-standard").
	if gcpBifurcatedServices[node.SourceService] && node.InstanceType != "" {
		return h.resolveGCPBifurcated(ctx, node, info, qty, hours)
	}

	if node.InstanceType == "" {
		return errRes("missing_instance_type",
			fmt.Sprintf("instance_type is required for source_service %q", node.SourceService))
	}

	os := node.OS
	if os == "" {
		os = "linux"
	}

	key := pricing.CanonicalKey{
		Provider:     node.Provider,
		Region:       node.Region,
		Service:      info.Service,
		ResourceType: info.ResourceType,
		InstanceType: node.InstanceType,
		BillingModel: info.BillingModel,
		OS:           os,
	}

	candidate, err := selector.Select(ctx, key)
	if err != nil {
		return errRes("lookup_error", fmt.Sprintf("DB lookup failed: %v", err))
	}

	// Primary lookup missed — try instance_type-only fallback.
	// This handles:
	//   Azure services stored under (other/other) by FilterAzureRecord
	//   GCP non-compute services stored under (lowercase-name/generic)
	//   Any service where the (service, resource_type) mapping is uncertain
	if candidate == nil {
		candidates, fallbackErr := h.repo.GetPriceCandidatesByInstanceTypeOnly(
			ctx, node.Provider, node.Region, node.InstanceType, info.BillingModel, os,
		)
		if fallbackErr == nil && len(candidates) > 0 {
			best := selectBest(candidates)
			candidate = &best
			h.log.InfoContext(ctx, "direct.resolve.fallback_hit",
				slog.String("node_id", node.NodeID),
				slog.String("source_service", node.SourceService),
				slog.String("instance_type", node.InstanceType),
				slog.String("matched_service", best.Service),
				slog.String("matched_resource_type", best.ResourceType),
			)
		}
	}

	if candidate == nil {
		return errRes("price_not_found",
			fmt.Sprintf("No price for %s/%s/%s in %s", node.SourceService, node.InstanceType, node.Provider, node.Region))
	}

	costPerUnit := candidate.UnitPrice * hours
	totalCost := costPerUnit * float64(qty)

	return DirectResolution{
		NodeID:   node.NodeID,
		OptionID: node.OptionID,
		Status:   "ok",
		Result: &DirectResult{
			Provider:      node.Provider,
			Region:        node.Region,
			SourceService: node.SourceService,
			InstanceType:  node.InstanceType,
			UnitPrice:     candidate.UnitPrice,
			Unit:          candidate.Unit,
			Hours:         hours,
			Quantity:      qty,
			CostPerUnit:   round(costPerUnit, 6),
			TotalCost:     round(totalCost, 6),
			Currency:      candidate.Currency,
			EffectiveDate: candidate.EffectiveDate.Format(time.RFC3339),
			BillingModel:  info.BillingModel,
		},
	}
}

// resolveContainer handles Fargate / Container Apps / Cloud Run pricing.
// These services bill separately for vCPU-hours and memory-hours.
// The per-unit prices are stored as individual candidates with distinct Unit values
// (e.g. "vCPU-Hours" and "GB-Hours"). We query all candidates, split by unit,
// pick the best (latest effective date) for each, then combine.
func (h *DirectResolveHandler) resolveContainer(
	ctx context.Context, node DirectNode,
	info serviceInfo, qty int, hours float64,
) DirectResolution {
	errRes := func(code, msg string) DirectResolution {
		return DirectResolution{
			NodeID:   node.NodeID,
			OptionID: node.OptionID,
			Status:   "error",
			Error:    &DirectError{Code: code, Message: msg},
		}
	}

	// Determine the instance_type key for this container service in the DB.
	// AWS Fargate → "AWS-Fargate"; Azure Container Apps → "Consumption"; Cloud Run → varies.
	containerInstanceType := containerInstanceTypeFor(node.SourceService, node.Config)
	if containerInstanceType == "" {
		return errRes("no_container_sku",
			fmt.Sprintf("Cannot determine container SKU for source_service %q", node.SourceService))
	}

	// Read vCPU count and memory (GB) from config.
	// IMPORTANT: For ECS Fargate, "cpu" field is in Fargate CPU UNITS (1024 = 1 vCPU).
	// Always prefer "cpu_vcpu" (actual vCPU count) over "cpu" (Fargate units).
	cpuVCPU := configFloat(node.Config, "cpu_vcpu", "vcpus", "vcpu")
	if cpuVCPU <= 0 {
		// "cpu" field might be Fargate units (multiples of 256, e.g. 2048 = 2 vCPU)
		// or a raw vCPU count (e.g. 2 for a non-Fargate container)
		rawCPU := configFloat(node.Config, "cpu")
		if rawCPU >= 256 {
			// Fargate CPU units: 256=0.25vCPU, 512=0.5, 1024=1, 2048=2, 4096=4
			cpuVCPU = rawCPU / 1024.0
		} else if rawCPU > 0 {
			cpuVCPU = rawCPU // already in vCPU (e.g. Azure Container Apps uses 2.0)
		}
	}
	memGB := configFloat(node.Config, "memory_gb", "memory_gb_per_replica")
	if memGB == 0 {
		memMB := configFloat(node.Config, "memory_mb", "memory")
		if memMB > 0 {
			memGB = memMB / 1024.0
		}
	}
	if cpuVCPU <= 0 && memGB <= 0 {
		// No sizing info — fall back to placeholder instance_type pricing
		return errRes("missing_container_sizing",
			fmt.Sprintf("cpu_vcpu and memory_gb are required in config for container pricing (source_service=%q)", node.SourceService))
	}

	// Query all candidates for this container SKU without OS filter
	key := pricing.CanonicalKey{
		Provider:     node.Provider,
		Region:       node.Region,
		Service:      info.Service,
		ResourceType: info.ResourceType,
		InstanceType: containerInstanceType,
		BillingModel: info.BillingModel,
		OS:           "",
	}

	candidates, err := h.repo.GetPriceCandidatesAnyOS(ctx, key)
	if err != nil {
		return errRes("lookup_error", fmt.Sprintf("DB lookup failed: %v", err))
	}
	if len(candidates) == 0 {
		return errRes("price_not_found",
			fmt.Sprintf("No container price for %s/%s in %s", node.SourceService, containerInstanceType, node.Region))
	}

	// Split candidates into vCPU-hour and memory-hour buckets
	var vcpuCandidates, memCandidates []pricing.PriceCandidate
	for _, c := range candidates {
		unitLower := strings.ToLower(c.Unit)
		if strings.Contains(unitLower, "vcpu") || strings.Contains(unitLower, "cpu") {
			vcpuCandidates = append(vcpuCandidates, c)
		} else if strings.Contains(unitLower, "gb") || strings.Contains(unitLower, "mem") {
			memCandidates = append(memCandidates, c)
		}
	}

	// If no bifurcation (single price record), price as standard hourly
	if len(vcpuCandidates) == 0 && len(memCandidates) == 0 {
		// All candidates are undifferentiated — pick best and apply to total vCPU
		best := selectBest(candidates)
		totalCost := best.UnitPrice * hours * cpuVCPU * float64(qty)
		return DirectResolution{
			NodeID:   node.NodeID,
			OptionID: node.OptionID,
			Status:   "ok",
			Result: &DirectResult{
				Provider:      node.Provider,
				Region:        node.Region,
				SourceService: node.SourceService,
				InstanceType:  containerInstanceType,
				UnitPrice:     best.UnitPrice,
				Unit:          best.Unit,
				Hours:         hours,
				Quantity:      qty,
				CostPerUnit:   round(best.UnitPrice*hours*cpuVCPU, 6),
				TotalCost:     round(totalCost, 6),
				Currency:      best.Currency,
				EffectiveDate: best.EffectiveDate.Format(time.RFC3339),
				BillingModel:  info.BillingModel,
			},
		}
	}

	// Bifurcated: separate vCPU-hour and GB-hour pricing
	currency := "USD"
	effectiveDate := time.Time{}

	var lines []BifurcationLine
	var totalCost float64

	if len(vcpuCandidates) > 0 && cpuVCPU > 0 {
		best := selectBest(vcpuCandidates)
		sub := best.UnitPrice * cpuVCPU * hours * float64(qty)
		totalCost += sub
		currency = best.Currency
		if best.EffectiveDate.After(effectiveDate) {
			effectiveDate = best.EffectiveDate
		}
		lines = append(lines, BifurcationLine{
			Label:     "vCPU hours",
			Unit:      best.Unit,
			UnitPrice: best.UnitPrice,
			Quantity:  cpuVCPU,
			Hours:     hours,
			SubTotal:  round(sub, 6),
		})
	}

	if len(memCandidates) > 0 && memGB > 0 {
		best := selectBest(memCandidates)
		sub := best.UnitPrice * memGB * hours * float64(qty)
		totalCost += sub
		if currency == "USD" {
			currency = best.Currency
		}
		if best.EffectiveDate.After(effectiveDate) {
			effectiveDate = best.EffectiveDate
		}
		lines = append(lines, BifurcationLine{
			Label:     "GB-memory hours",
			Unit:      best.Unit,
			UnitPrice: best.UnitPrice,
			Quantity:  memGB,
			Hours:     hours,
			SubTotal:  round(sub, 6),
		})
	}

	if effectiveDate.IsZero() {
		effectiveDate = time.Now()
	}

	return DirectResolution{
		NodeID:   node.NodeID,
		OptionID: node.OptionID,
		Status:   "ok",
		Result: &DirectResult{
			Provider:      node.Provider,
			Region:        node.Region,
			SourceService: node.SourceService,
			InstanceType:  containerInstanceType,
			UnitPrice:     0,
			Unit:          "bifurcated",
			Hours:         hours,
			Quantity:      qty,
			CostPerUnit:   round(totalCost/float64(qty), 6),
			TotalCost:     round(totalCost, 6),
			Currency:      currency,
			EffectiveDate: effectiveDate.Format(time.RFC3339),
			BillingModel:  info.BillingModel,
			Bifurcation:   lines,
		},
	}
}

// containerInstanceTypeFor returns the SKU to use for DB lookup for a container service.
func containerInstanceTypeFor(sourceService string, config map[string]interface{}) string {
	switch sourceService {
	case "AmazonECS":
		return "AWS-Fargate"
	case "Container Apps":
		// Azure Container Apps bills under the "Consumption" SKU
		return "Consumption"
	case "Cloud Run":
		// GCP Cloud Run uses "cpu-second" or "memory-second" SKUs in some regions;
		// fall back to the vCPU-second meter name used during ingestion.
		return "cpu-second"
	}
	return ""
}

// configFloat reads a float64 value from config, trying keys in order.
func configFloat(config map[string]interface{}, keys ...string) float64 {
	if config == nil {
		return 0
	}
	for _, k := range keys {
		v, ok := config[k]
		if !ok {
			continue
		}
		switch val := v.(type) {
		case float64:
			return val
		case int:
			return float64(val)
		case int64:
			return float64(val)
		case json.Number:
			f, _ := val.Float64()
			return f
		case string:
			var f float64
			if _, err := fmt.Sscanf(val, "%f", &f); err == nil {
				return f
			}
		}
	}
	return 0
}

// resolveGCPBifurcated handles GCP Compute Engine and Cloud SQL where pricing is stored
// as separate CPU and RAM records keyed by "{prefix}-cpu" and "{prefix}-ram".
//
// The catalog instance_type may be:
//   - GCE/GKE: "e2-standard-2", "n2-standard-4", "n2d-standard-2" (full machine type)
//   - Cloud SQL: "db-custom-2-4096", "db-custom-4-16384", "db-n1-standard-2"
//
// We derive the DB prefix by stripping the size suffix, then query for -cpu and -ram
// keys. vCPU and memory counts come from the node's Config.
func (h *DirectResolveHandler) resolveGCPBifurcated(
	ctx context.Context, node DirectNode,
	info serviceInfo, qty int, hours float64,
) DirectResolution {
	errRes := func(code, msg string) DirectResolution {
		return DirectResolution{
			NodeID: node.NodeID, OptionID: node.OptionID,
			Status: "error", Error: &DirectError{Code: code, Message: msg},
		}
	}

	// Derive the normalized prefix from the catalog instance_type.
	// "e2-standard-2"      → "e2-standard"
	// "n2-standard-4"      → "n2-standard"
	// "n2d-standard-2"     → "n2d-standard"
	// "db-custom-2-4096"   → "db-custom"
	// "db-n1-standard-2"   → "db-n1-standard-2"  (no extra suffix to strip)
	prefix := deriveGCPPrefix(node.InstanceType)
	cpuKey := prefix + "-cpu"
	ramKey := prefix + "-ram"

	// vCPU and memory from config
	cpuVCPU := configFloat(node.Config, "cpu_vcpu", "vcpu", "cpu")
	memGB := configFloat(node.Config, "memory_gb", "ram_gb")
	if memGB == 0 {
		memMB := configFloat(node.Config, "memory_mb", "memory")
		memGB = memMB / 1024.0
	}

	// Cloud SQL: vCPU from tier name if not in config
	if node.SourceService == "Cloud SQL" && cpuVCPU == 0 {
		cpuVCPU = extractVCPUFromTierName(node.InstanceType)
	}
	if node.SourceService == "Cloud SQL" && memGB == 0 {
		memGB = extractMemGBFromTierName(node.InstanceType)
	}

	currency := "USD"
	var totalCost float64
	var lines []BifurcationLine
	var effectiveDate time.Time

	// Query CPU price
	cpuCandidates, err := h.repo.GetPriceCandidatesAnyOS(ctx, pricing.CanonicalKey{
		Provider: node.Provider, Region: node.Region,
		Service: info.Service, ResourceType: info.ResourceType,
		InstanceType: cpuKey, BillingModel: info.BillingModel, OS: "",
	})
	if err == nil && len(cpuCandidates) > 0 && cpuVCPU > 0 {
		best := selectBest(cpuCandidates)
		sub := best.UnitPrice * cpuVCPU * hours * float64(qty)
		totalCost += sub
		currency = best.Currency
		if best.EffectiveDate.After(effectiveDate) {
			effectiveDate = best.EffectiveDate
		}
		lines = append(lines, BifurcationLine{
			Label: "vCPU hours", Unit: best.Unit, UnitPrice: best.UnitPrice,
			Quantity: cpuVCPU, Hours: hours, SubTotal: round(sub, 6),
		})
	}

	// Query RAM price
	ramCandidates, err := h.repo.GetPriceCandidatesAnyOS(ctx, pricing.CanonicalKey{
		Provider: node.Provider, Region: node.Region,
		Service: info.Service, ResourceType: info.ResourceType,
		InstanceType: ramKey, BillingModel: info.BillingModel, OS: "",
	})
	if err == nil && len(ramCandidates) > 0 && memGB > 0 {
		best := selectBest(ramCandidates)
		sub := best.UnitPrice * memGB * hours * float64(qty)
		totalCost += sub
		if best.EffectiveDate.After(effectiveDate) {
			effectiveDate = best.EffectiveDate
		}
		lines = append(lines, BifurcationLine{
			Label: "GB-memory hours", Unit: best.Unit, UnitPrice: best.UnitPrice,
			Quantity: memGB, Hours: hours, SubTotal: round(sub, 6),
		})
	}

	if len(lines) == 0 {
		// Both lookups failed — try fallback by full instance_type
		candidates, _ := h.repo.GetPriceCandidatesByInstanceTypeOnly(
			ctx, node.Provider, node.Region, node.InstanceType, info.BillingModel, "linux",
		)
		if len(candidates) > 0 {
			best := selectBest(candidates)
			totalCost = best.UnitPrice * hours * float64(qty)
			return DirectResolution{
				NodeID: node.NodeID, OptionID: node.OptionID, Status: "ok",
				Result: &DirectResult{
					Provider: node.Provider, Region: node.Region,
					SourceService: node.SourceService, InstanceType: node.InstanceType,
					UnitPrice: best.UnitPrice, Unit: best.Unit,
					Hours: hours, Quantity: qty,
					CostPerUnit:   round(best.UnitPrice*hours, 6),
					TotalCost:     round(totalCost, 6),
					Currency:      best.Currency,
					EffectiveDate: best.EffectiveDate.Format(time.RFC3339),
					BillingModel:  info.BillingModel,
				},
			}
		}
		return errRes("price_not_found",
			fmt.Sprintf("No CPU or RAM price found for %s/%s in %s (tried %s and %s)",
				node.SourceService, node.InstanceType, node.Region, cpuKey, ramKey))
	}

	if effectiveDate.IsZero() {
		effectiveDate = time.Now()
	}

	return DirectResolution{
		NodeID: node.NodeID, OptionID: node.OptionID, Status: "ok",
		Result: &DirectResult{
			Provider: node.Provider, Region: node.Region,
			SourceService: node.SourceService, InstanceType: node.InstanceType,
			UnitPrice: 0, Unit: "bifurcated",
			Hours: hours, Quantity: qty,
			CostPerUnit:   round(totalCost/float64(qty), 6),
			TotalCost:     round(totalCost, 6),
			Currency:      currency,
			EffectiveDate: effectiveDate.Format(time.RFC3339),
			BillingModel:  info.BillingModel,
			Bifurcation:   lines,
		},
	}
}

// deriveGCPPrefix converts a catalog instance_type to its DB key prefix.
// "e2-standard-2"    → "e2-standard"
// "n2d-standard-2"   → "n2d-standard"
// "db-custom-2-4096" → "db-custom"
// "db-n1-standard-2" → "db-n1-standard-2"
func deriveGCPPrefix(instanceType string) string {
	if instanceType == "" {
		return ""
	}
	// Cloud SQL custom tiers: "db-custom-{vcpu}-{mb}" → "db-custom"
	if strings.HasPrefix(instanceType, "db-custom-") {
		return "db-custom"
	}
	// Cloud SQL named tiers: "db-n1-standard-2" → "db-n1-standard-2" (no suffix to strip)
	if strings.HasPrefix(instanceType, "db-") {
		return instanceType
	}
	// GCE machine types: strip the trailing numeric size
	// "e2-standard-2" → "e2-standard", "n2-highmem-16" → "n2-highmem"
	parts := strings.Split(instanceType, "-")
	if len(parts) >= 3 {
		// Check if last part is numeric
		last := parts[len(parts)-1]
		if last != "" {
			isNum := true
			for _, c := range last {
				if c < '0' || c > '9' {
					isNum = false
					break
				}
			}
			if isNum {
				return strings.Join(parts[:len(parts)-1], "-")
			}
		}
	}
	return instanceType
}

// extractVCPUFromTierName parses vCPU count from Cloud SQL custom tier name.
// "db-custom-2-4096" → 2, "db-n1-standard-4" → 4
func extractVCPUFromTierName(tier string) float64 {
	if strings.HasPrefix(tier, "db-custom-") {
		// "db-custom-{vcpu}-{mem_mb}"
		rest := strings.TrimPrefix(tier, "db-custom-")
		parts := strings.SplitN(rest, "-", 2)
		if len(parts) >= 1 {
			var v float64
			if _, err := fmt.Sscanf(parts[0], "%f", &v); err == nil {
				return v
			}
		}
	}
	// "db-n1-standard-2" → look for trailing number
	parts := strings.Split(tier, "-")
	if len(parts) > 0 {
		last := parts[len(parts)-1]
		var v float64
		if _, err := fmt.Sscanf(last, "%f", &v); err == nil {
			return v
		}
	}
	return 0
}

// extractMemGBFromTierName parses memory in GB from Cloud SQL custom tier name.
// "db-custom-2-4096" → 4.0 (4096 MB / 1024), "db-n1-standard-2" → 3.75 (well-known)
func extractMemGBFromTierName(tier string) float64 {
	if strings.HasPrefix(tier, "db-custom-") {
		// "db-custom-{vcpu}-{mem_mb}"
		rest := strings.TrimPrefix(tier, "db-custom-")
		parts := strings.SplitN(rest, "-", 2)
		if len(parts) >= 2 {
			var v float64
			if _, err := fmt.Sscanf(parts[1], "%f", &v); err == nil {
				return v / 1024.0
			}
		}
	}
	// Well-known Cloud SQL predefined tier memory (GB)
	wellKnown := map[string]float64{
		"db-f1-micro":      0.6,
		"db-g1-small":      1.7,
		"db-n1-standard-1": 3.75,
		"db-n1-standard-2": 7.5,
		"db-n1-standard-4": 15.0,
		"db-n1-standard-8": 30.0,
		"db-n2-standard-2": 8.0,
		"db-n2-standard-4": 16.0,
		"db-n2-standard-8": 32.0,
	}
	if v, ok := wellKnown[tier]; ok {
		return v
	}
	return 0
}

// selectBest picks the candidate with the latest effective date (highest price on tie).
func selectBest(candidates []pricing.PriceCandidate) pricing.PriceCandidate {
	best := candidates[0]
	for _, c := range candidates[1:] {
		if c.EffectiveDate.After(best.EffectiveDate) {
			best = c
		} else if c.EffectiveDate.Equal(best.EffectiveDate) && c.UnitPrice > best.UnitPrice {
			best = c
		}
	}
	return best
}
