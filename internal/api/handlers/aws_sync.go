package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/cost-engine/cost-engine/internal/database"
	"github.com/cost-engine/cost-engine/internal/ingestion"
	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/gin-gonic/gin"
)

// AWSSyncHandler handles AWS pricing synchronization.
type AWSSyncHandler struct {
	repo   *database.Repository
	log    *logger.Logger
	config IngestionConfig
}

// NewAWSSyncHandler creates a new AWS sync handler.
func NewAWSSyncHandler(repo *database.Repository, log *logger.Logger) *AWSSyncHandler {
	return &AWSSyncHandler{
		repo:   repo,
		log:    log,
		config: LoadIngestionConfig(),
	}
}

// AWSSyncRequest represents the AWS sync request.
// When Regions is empty, all regions are auto-discovered from the AWS pricing region index.
type AWSSyncRequest struct {
	Regions []string `json:"regions" swaggertype:"array,string"`
}

// Handle godoc
// @Summary Sync AWS pricing data
// @Description Fetches and ingests AWS pricing data for all supported services.
// @Description
// @Description **Regions** (optional): when omitted, regions are auto-discovered from the AWS
// @Description pricing region index (`/offers/v1.0/aws/AmazonEC2/current/region_index.json`).
// @Description Override with the `AWS_REGIONS` environment variable or pass explicit regions in the body.
// @Description
// @Description **Services**: controlled by `AWS_DISCOVERY_MODE` env var:
// @Description - `curated` (default): 48 production-ready services
// @Description - `dynamic`: auto-discover all services from AWS offer index
// @Description - `custom`: use `AWS_SERVICES` env var (comma-separated service codes)
// @Description
// @Description **Performance**: uses per-region pricing endpoints (~8 MB) instead of the global
// @Description file (~1.5 GB) with automatic fallback for global-only services.
// @Tags sync
// @Accept json
// @Produce json
// @Param request body AWSSyncRequest false "Regions to sync (omit to auto-discover all regions)"
// @Success 200 {object} MultiSyncResponse
// @Failure 500 {object} ErrorResponse
// @Router /sync/aws [post]
func (h *AWSSyncHandler) Handle(c *gin.Context) {
	ctx := context.Background()

	var req AWSSyncRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		// If body is empty or malformed, we'll use defaults
		h.log.DebugContext(ctx, "aws.sync.request_body_parse_skipped", slog.String("error", err.Error()))
	}

	regions := sanitizeRegions(req.Regions)
	if len(regions) == 0 {
		var discErr error
		regions, discErr = h.resolveAWSRegions(ctx)
		if discErr != nil {
			h.log.ErrorContext(ctx, "aws.sync.region_discovery_failed", slog.String("error", discErr.Error()))
			c.JSON(http.StatusInternalServerError, ErrorResponse{
				Error:   "region_discovery_failed",
				Message: fmt.Sprintf("Failed to discover AWS regions: %v", discErr),
			})
			return
		}
	}

	// Get list of AWS services to sync (respects AWS_DISCOVERY_MODE env var)
	services, mode := h.getAWSServices(ctx)
	h.log.InfoContext(ctx, "aws.services.selected",
		slog.String("mode", mode),
		slog.Int("service_count", len(services)),
	)

	// Clean up old AWS data before starting new sync
	if err := h.repo.DeletePricesForProvider("aws"); err != nil {
		h.log.ErrorContext(ctx, "aws.sync.cleanup_failed", slog.String("error", err.Error()))
		// Continue anyway - not fatal
	}

	h.log.InfoContext(ctx, "aws.sync.start",
		slog.Any("regions", regions),
		slog.Int("service_count", len(services)),
	)

	// Create ONE pricing version for all services (shared across all)
	versionDate := time.Now().UTC().Truncate(24 * time.Hour)
	versionID, err := h.repo.CreatePricingVersion("aws", versionDate)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Error:   "version_create_failed",
			Message: fmt.Sprintf("Failed to create pricing version: %v", err),
		})
		return
	}

	// Shared batch accumulator across all services and regions
	batch := NewBatchAccumulator(h.repo, versionID, h.config.BatchSize)
	totalRejected := 0
	results := make([]SyncResponse, 0)
	successCount := 0
	failCount := 0

	for _, service := range services {
		for _, region := range regions {
			startTime := time.Now()
			candidates, rejected, err := h.syncOne(ctx, region, service, versionID, batch)
			totalRejected += rejected

			status := "success"
			msg := fmt.Sprintf("Synced %s in %s", service, region)
			if err != nil {
				status = "failed"
				msg = err.Error()
				failCount++
				h.log.ErrorContext(ctx, "aws.sync.item_failed",
					slog.String("region", region),
					slog.String("service", service),
					slog.String("error", err.Error()),
				)
			} else {
				successCount++
			}

			results = append(results, SyncResponse{
				Provider:         "aws",
				Status:           status,
				VersionID:        versionID,
				CandidatesStored: candidates,
				Rejected:         rejected,
				Duration:         time.Since(startTime),
				Message:          msg,
			})
		}
	}

	// Flush remaining candidates
	if err := batch.Flush(ctx); err != nil {
		h.log.ErrorContext(ctx, "aws.sync.flush_error", slog.String("error", err.Error()))
		_ = h.repo.FailPricingVersion(ctx, versionID, err.Error())
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Error:   "flush_failed",
			Message: fmt.Sprintf("Failed to flush final batch: %v", err),
		})
		return
	}

	// Commit or fail the version based on results
	// Only fail if ALL services failed OR if no data was stored
	if successCount == 0 || batch.Total() == 0 {
		_ = h.repo.FailPricingVersion(ctx, versionID, fmt.Sprintf("All %d services failed to sync", failCount))
	} else {
		if err := h.repo.CommitPricingVersion(ctx, versionID, int64(batch.Total())); err != nil {
			h.log.ErrorContext(ctx, "aws.sync.commit_error", slog.String("error", err.Error()))
		}
		// Log warning if there were partial failures
		if failCount > 0 {
			h.log.WarnContext(ctx, "aws.sync.partial_failure",
				slog.Int("success", successCount),
				slog.Int("failed", failCount),
				slog.Int("stored", batch.Total()),
			)
		}
	}

	c.JSON(http.StatusOK, MultiSyncResponse{Results: results})
}

func (h *AWSSyncHandler) syncOne(ctx context.Context, region, service, versionID string, batch *BatchAccumulator) (int, int, error) {
	h.log.InfoContext(ctx, "aws.sync.processing",
		slog.String("region", region),
		slog.String("service", service),
	)

	// Prefer the region-specific index — orders of magnitude smaller than the global file
	// (e.g. EC2: ~8 MB per region vs ~1.5 GB global).  Fall back to the global endpoint
	// for services that don't publish per-region indexes (returns 403 or 404).
	regionURL := fmt.Sprintf(
		"https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/%s/current/%s/index.json",
		service, region,
	)

	h.log.DebugContext(ctx, "aws.sync.trying_region_url", slog.String("url", regionURL))

	resp, err := http.Get(regionURL)
	if err != nil {
		return 0, 0, fmt.Errorf("fetch failed: %w", err)
	}

	// Services with no region-specific index return 404 or 403; fall back to global.
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden {
		resp.Body.Close()
		h.log.DebugContext(ctx, "aws.sync.region_url_unavailable",
			slog.String("region", region),
			slog.String("service", service),
			slog.String("fallback", "global"),
		)
		globalURL := fmt.Sprintf(
			"https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/%s/current/index.json",
			service,
		)
		resp, err = http.Get(globalURL)
		if err != nil {
			return 0, 0, fmt.Errorf("fetch failed (global fallback): %w", err)
		}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, 0, fmt.Errorf("AWS API returned status %d", resp.StatusCode)
	}

	// Use provided batch accumulator and version ID
	rejected := 0
	beforeCount := batch.Total()

	ingester := ingestion.NewAWSIngesterV2(region, h.log)
	candidates, errs := ingester.IngestFromReader(ctx, resp.Body)
	for candidate := range candidates {
		if err := batch.Add(ctx, *candidate); err != nil {
			return 0, rejected, fmt.Errorf("batch add failed: %w", err)
		}
	}
	if err := <-errs; err != nil {
		return 0, rejected, fmt.Errorf("ingestion failed: %w", err)
	}

	candidatesStored := batch.Total() - beforeCount

	h.log.InfoContext(ctx, "aws.sync.item_complete",
		slog.String("region", region),
		slog.String("service", service),
		slog.Int("candidates", candidatesStored),
	)

	return candidatesStored, rejected, nil
}

// SyncProgrammatic performs AWS sync programmatically without HTTP context.
// Used by cron scheduler and other non-HTTP callers.
func (h *AWSSyncHandler) SyncProgrammatic(ctx context.Context, regions, services []string) error {
	if len(regions) == 0 {
		var err error
		regions, err = h.resolveAWSRegions(ctx)
		if err != nil {
			return fmt.Errorf("failed to discover AWS regions: %w", err)
		}
	}
	if len(services) == 0 {
		// Default to all supported AWS services
		services = []string{"AmazonEC2", "AmazonRDS", "AmazonElastiCache", "AmazonRedshift", "AWSLambda", "AmazonDynamoDB"}
	}

	h.log.InfoContext(ctx, "aws.sync.start",
		slog.Any("regions", regions),
		slog.Any("services", services),
	)

	// Create ONE pricing version for all services
	versionDate := time.Now().UTC().Truncate(24 * time.Hour)
	versionID, err := h.repo.CreatePricingVersion("aws", versionDate)
	if err != nil {
		return fmt.Errorf("create_version_failed: %w", err)
	}

	// Shared batch accumulator
	batch := NewBatchAccumulator(h.repo, versionID, h.config.BatchSize)

	for _, region := range regions {
		for _, service := range services {
			if _, _, err := h.syncOne(ctx, region, service, versionID, batch); err != nil {
				h.log.ErrorContext(ctx, "aws.sync.item_error",
					slog.String("region", region),
					slog.String("service", service),
					slog.String("error", err.Error()),
				)
			}
		}
	}

	// Final flush
	if err := batch.Flush(ctx); err != nil {
		h.log.ErrorContext(ctx, "aws.sync.flush_error", slog.String("error", err.Error()))
	}

	// Commit version
	if err := h.repo.CommitPricingVersion(ctx, versionID, int64(batch.Total())); err != nil {
		return fmt.Errorf("commit_version_failed: %w", err)
	}

	h.log.InfoContext(ctx, "aws.sync.complete",
		slog.String("version_id", versionID),
		slog.Int("total_candidates", batch.Total()),
	)

	return nil
}

// getAWSServices returns the list of AWS services to sync based on AWS_DISCOVERY_MODE:
//   - "curated" (default): 48 production-ready services with known pricing
//   - "dynamic": Auto-discover all services from AWS pricing index (slow, 2-4 hours)
//   - "custom": Use AWS_SERVICES env var (comma-separated service codes)
func (h *AWSSyncHandler) getAWSServices(ctx context.Context) ([]string, string) {
	mode := os.Getenv("AWS_DISCOVERY_MODE")
	if mode == "" {
		mode = "curated" // default
	}

	switch mode {
	case "dynamic":
		h.log.InfoContext(ctx, "aws.discovery.mode.dynamic")
		services, err := h.discoverAWSServices(ctx)
		if err != nil {
			h.log.WarnContext(ctx, "aws.discovery.failed", slog.String("error", err.Error()))
			h.log.InfoContext(ctx, "aws.discovery.fallback_to_curated")
			return h.getCuratedAWSServices(), "curated-fallback"
		}
		return services, "dynamic"

	case "custom":
		h.log.InfoContext(ctx, "aws.discovery.mode.custom")
		servicesStr := os.Getenv("AWS_SERVICES")
		if servicesStr == "" {
			h.log.WarnContext(ctx, "aws.custom.empty", slog.String("msg", "AWS_SERVICES not set, using curated"))
			return h.getCuratedAWSServices(), "curated-fallback"
		}
		services := []string{}
		for _, s := range strings.Split(servicesStr, ",") {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				services = append(services, trimmed)
			}
		}
		return services, "custom"

	default:
		h.log.InfoContext(ctx, "aws.discovery.mode.curated")
		return h.getCuratedAWSServices(), "curated"
	}
}

// getCuratedAWSServices returns the production-tested list of 48 AWS services with known pricing data
func (h *AWSSyncHandler) getCuratedAWSServices() []string {
	return []string{
		// Compute (6)
		"AmazonEC2", "AWSLambda", "AmazonECS", "AmazonEKS", "AWSBatch", "AmazonLightsail",
		// Storage (8)
		"AmazonS3", "AmazonEBS", "AmazonEFS", "AmazonFSx", "AWSBackup", "AmazonS3GlacierDeepArchive", "AWSStorageGateway", "AmazonS3Glacier",
		// Database (10)
		"AmazonRDS", "AmazonDynamoDB", "AmazonElastiCache", "AmazonRedshift", "AmazonNeptune", "AmazonDocumentDB", "AmazonMemoryDB", "AmazonKeyspaces", "AmazonTimestream", "AmazonQLDB",
		// Networking (6)
		"AmazonCloudFront", "AmazonVPC", "AWSELB", "AmazonRoute53", "AWSDirectConnect", "AmazonAPIGateway",
		// Analytics (6)
		"AmazonAthena", "AmazonEMR", "AmazonKinesis", "AWSGlue", "AmazonMSK", "AmazonOpenSearch",
		// ML/AI (5)
		"AmazonSageMaker", "AmazonRekognition", "AmazonComprehend", "AmazonTranscribe", "AmazonBedrock",
		// Containers & Orchestration (2)
		"AmazonECR", "AWSAppRunner",
		// Application Integration (3)
		"AmazonSNS", "AmazonSQS", "AmazonEventBridge",
		// Security & Identity (2)
		"AWSSecretsManager", "AWSWAF",
	}
}

// resolveAWSRegions returns the AWS regions to sync.
// Priority: AWS_REGIONS env var → dynamic discovery from pricing region index.
func (h *AWSSyncHandler) resolveAWSRegions(ctx context.Context) ([]string, error) {
	if envVal := os.Getenv("AWS_REGIONS"); envVal != "" {
		var regions []string
		for _, r := range strings.Split(envVal, ",") {
			if trimmed := strings.TrimSpace(r); trimmed != "" {
				regions = append(regions, trimmed)
			}
		}
		h.log.InfoContext(ctx, "aws.regions.from_env", slog.Int("count", len(regions)))
		return regions, nil
	}
	return h.discoverAWSRegions(ctx)
}

// discoverAWSRegions fetches all available AWS pricing regions from the official
// pricing region index. Only regions with a published per-region index are returned,
// which matches exactly the set of regions syncOne can fetch efficiently.
func (h *AWSSyncHandler) discoverAWSRegions(ctx context.Context) ([]string, error) {
	indexURL := "https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonEC2/current/region_index.json"
	h.log.InfoContext(ctx, "aws.regions.discovering", slog.String("url", indexURL))

	resp, err := http.Get(indexURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch AWS region index: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("AWS region index returned status %d", resp.StatusCode)
	}

	var index struct {
		Regions map[string]struct {
			RegionCode string `json:"regionCode"`
		} `json:"regions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&index); err != nil {
		return nil, fmt.Errorf("failed to parse AWS region index: %w", err)
	}

	regions := make([]string, 0, len(index.Regions))
	for regionCode := range index.Regions {
		regions = append(regions, regionCode)
	}
	h.log.InfoContext(ctx, "aws.regions.discovered", slog.Int("count", len(regions)))
	return regions, nil
}

// discoverAWSServices fetches the list of all available AWS services from the pricing API
func (h *AWSSyncHandler) discoverAWSServices(ctx context.Context) ([]string, error) {
	// AWS Pricing API offers index endpoint
	offerIndexURL := "https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/index.json"

	h.log.InfoContext(ctx, "aws.discovery.start")

	resp, err := http.Get(offerIndexURL)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch AWS service index: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("AWS service index returned status %d", resp.StatusCode)
	}

	var index struct {
		Offers map[string]struct {
			OfferCode       string `json:"offerCode"`
			VersionIndexURL string `json:"versionIndexUrl"`
			CurrentVersion  string `json:"currentVersion"`
		} `json:"offers"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&index); err != nil {
		return nil, fmt.Errorf("failed to parse AWS service index: %w", err)
	}

	services := make([]string, 0, len(index.Offers))
	for _, offer := range index.Offers {
		if offer.OfferCode != "" {
			services = append(services, offer.OfferCode)
		}
	}

	h.log.InfoContext(ctx, "aws.discovery.complete", slog.Int("discovered_count", len(services)))

	return services, nil
}
