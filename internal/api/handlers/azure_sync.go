package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/cost-engine/cost-engine/internal/database"
	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/cost-engine/cost-engine/internal/pricing"
	"github.com/gin-gonic/gin"
)

// AzureSyncHandler handles Azure pricing synchronization.
type AzureSyncHandler struct {
	repo   *database.Repository
	log    *logger.Logger
	config IngestionConfig
}

// NewAzureSyncHandler creates a new Azure sync handler.
func NewAzureSyncHandler(repo *database.Repository, log *logger.Logger) *AzureSyncHandler {
	return &AzureSyncHandler{
		repo:   repo,
		log:    log,
		config: LoadIngestionConfig(),
	}
}

// AzureSyncRequest represents the Azure sync request.
// When Regions is empty, all Azure regions are auto-discovered via the Retail Prices API.
type AzureSyncRequest struct {
	Regions []string `json:"regions" swaggertype:"array,string"`
}

// Handle godoc
// @Summary Sync Azure pricing data
// @Description Fetches and ingests Azure pricing data via the Retail Prices API.
// @Description
// @Description **Regions** (optional): when omitted, all Azure regions are auto-discovered by querying
// @Description the Retail Prices API for a widely-available SKU and collecting unique `armRegionName` values.
// @Description Override with the `AZURE_REGIONS` environment variable or pass explicit regions in the body.
// @Description
// @Description Handles pagination automatically — all pages are consumed per region.
// @Tags sync
// @Accept json
// @Produce json
// @Param request body AzureSyncRequest false "Regions to sync (omit to auto-discover all regions)"
// @Success 200 {object} MultiSyncResponse
// @Failure 500 {object} ErrorResponse
// @Router /sync/azure [post]
func (h *AzureSyncHandler) Handle(c *gin.Context) {
	ctx := context.Background()

	var req AzureSyncRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.log.DebugContext(ctx, "azure.sync.request_body_parse_skipped", slog.String("error", err.Error()))
	}

	regions := sanitizeRegions(req.Regions)
	if len(regions) == 0 {
		var discErr error
		regions, discErr = h.resolveAzureRegions(ctx)
		if discErr != nil {
			h.log.ErrorContext(ctx, "azure.sync.region_discovery_failed", slog.String("error", discErr.Error()))
			c.JSON(http.StatusInternalServerError, ErrorResponse{
				Error:   "region_discovery_failed",
				Message: fmt.Sprintf("Failed to discover Azure regions: %v", discErr),
			})
			return
		}
	}

	h.log.InfoContext(ctx, "azure.sync.start",
		slog.Any("regions", regions),
	)

	// Clean up old Azure data before starting new sync
	if err := h.repo.DeletePricesForProvider("azure"); err != nil {
		h.log.ErrorContext(ctx, "azure.sync.cleanup_failed", slog.String("error", err.Error()))
		// Continue anyway - not fatal
	}

	// Create a SINGLE pricing version for this entire sync request (daily version)
	versionDate := time.Now().UTC().Truncate(24 * time.Hour)
	versionID, err := h.repo.CreatePricingVersion("azure", versionDate)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Error:   "version_create_failed",
			Message: fmt.Sprintf("Failed to create pricing version: %v", err),
		})
		return
	}

	// Shared batch accumulator for across all regions to optimize DB writes
	batch := NewBatchAccumulator(h.repo, versionID, h.config.BatchSize)
	results := make([]SyncResponse, 0)
	now := time.Now().UTC()

	for _, region := range regions {
		startTime := time.Now()
		candidates, rejected, err := h.syncOne(ctx, region, versionID, batch, now)

		status := "success"
		msg := fmt.Sprintf("Synced Azure services in %s", region)
		if err != nil {
			status = "failed"
			msg = err.Error()
			h.log.ErrorContext(ctx, "azure.sync.item_failed",
				slog.String("region", region),
				slog.String("error", err.Error()),
			)
		}

		results = append(results, SyncResponse{
			Provider:         "azure",
			Status:           status,
			VersionID:        versionID,
			CandidatesStored: candidates,
			Rejected:         rejected,
			Duration:         time.Since(startTime),
			Message:          msg,
		})
	}

	// Final flush and commit
	if err := batch.Flush(ctx); err != nil {
		_ = h.repo.FailPricingVersion(ctx, versionID, err.Error())
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "flush_failed", Message: err.Error()})
		return
	}

	totalStored := int64(batch.Total())
	if err := h.repo.CommitPricingVersion(ctx, versionID, totalStored); err != nil {
		h.log.ErrorContext(ctx, "azure.sync.commit_failed", slog.String("error", err.Error()))
		// We don't return 500 here if some regions succeeded, but we should log it.
	}

	c.JSON(http.StatusOK, MultiSyncResponse{Results: results})
}

func (h *AzureSyncHandler) syncOne(ctx context.Context, region string, versionID string, batch *BatchAccumulator, now time.Time) (int, int, error) {
	h.log.InfoContext(ctx, "azure.sync.processing",
		slog.String("region", region),
	)

	startCount := batch.Total()
	rejected := 0

	// Initial URL construction
	baseURL := "https://prices.azure.com/api/retail/prices"
	filter := fmt.Sprintf("armRegionName eq '%s'", region)
	params := url.Values{}
	params.Add("currencyCode", "USD")
	params.Add("$filter", filter)
	nextURL := fmt.Sprintf("%s?%s", baseURL, params.Encode())

	// Pagination loop
	for nextURL != "" {
		h.log.DebugContext(ctx, "azure.sync.fetching", slog.String("url", nextURL))

		resp, err := http.Get(nextURL)
		if err != nil {
			return batch.Total() - startCount, rejected, fmt.Errorf("fetch failed: %w", err)
		}

		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return batch.Total() - startCount, rejected, fmt.Errorf("Azure API returned status %d", resp.StatusCode)
		}

		var azureData struct {
			Items    []pricing.AzureRawRecord `json:"Items"`
			NextPage string                   `json:"NextPageLink"`
		}

		if err := h.decodeAzureResponse(resp.Body, &azureData); err != nil {
			resp.Body.Close()
			return batch.Total() - startCount, rejected, fmt.Errorf("decode failed: %w", err)
		}
		resp.Body.Close()

		// Process items incrementally
		for _, record := range azureData.Items {
			candidate, _ := pricing.FilterAzureRecord(record, region, now)
			if candidate == nil {
				rejected++
				continue
			}

			if err := batch.Add(ctx, *candidate); err != nil {
				return batch.Total() - startCount, rejected, fmt.Errorf("batch add failed: %w", err)
			}
		}

		// Update URL for next page
		nextURL = azureData.NextPage
	}

	return batch.Total() - startCount, rejected, nil
}

func (h *AzureSyncHandler) decodeAzureResponse(r io.Reader, v any) error {
	// Simple JSON decode for Azure since it's typically much smaller than AWS
	return json.NewDecoder(r).Decode(v)
}

// resolveAzureRegions returns the Azure regions to sync.
// Priority: AZURE_REGIONS env var → dynamic discovery via Retail Prices API.
func (h *AzureSyncHandler) resolveAzureRegions(ctx context.Context) ([]string, error) {
	if envVal := os.Getenv("AZURE_REGIONS"); envVal != "" {
		var regions []string
		for _, r := range strings.Split(envVal, ",") {
			if trimmed := strings.TrimSpace(r); trimmed != "" {
				regions = append(regions, trimmed)
			}
		}
		h.log.InfoContext(ctx, "azure.regions.from_env", slog.Int("count", len(regions)))
		return regions, nil
	}
	return h.discoverAzureRegions(ctx)
}

// discoverAzureRegions discovers all available Azure regions by querying the
// Retail Prices API for a commonly available SKU and collecting unique armRegionName values.
func (h *AzureSyncHandler) discoverAzureRegions(ctx context.Context) ([]string, error) {
	h.log.InfoContext(ctx, "azure.regions.discovering")

	// Standard_D2s_v3 is available in virtually every general-purpose Azure region.
	baseURL := "https://prices.azure.com/api/retail/prices"
	params := url.Values{}
	params.Add("currencyCode", "USD")
	params.Add("$filter", "priceType eq 'Consumption' and armSkuName eq 'Standard_D2s_v3'")
	nextURL := fmt.Sprintf("%s?%s", baseURL, params.Encode())

	seen := make(map[string]struct{})
	var regions []string

	for nextURL != "" {
		resp, err := http.Get(nextURL)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch Azure region list: %w", err)
		}

		var page struct {
			Items []struct {
				ArmRegionName string `json:"armRegionName"`
			} `json:"Items"`
			NextPage string `json:"NextPageLink"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
			resp.Body.Close()
			return nil, fmt.Errorf("failed to parse Azure region list: %w", err)
		}
		resp.Body.Close()

		for _, item := range page.Items {
			if item.ArmRegionName != "" {
				if _, exists := seen[item.ArmRegionName]; !exists {
					seen[item.ArmRegionName] = struct{}{}
					regions = append(regions, item.ArmRegionName)
				}
			}
		}
		nextURL = page.NextPage
	}

	h.log.InfoContext(ctx, "azure.regions.discovered", slog.Int("count", len(regions)))
	return regions, nil
}

// SyncProgrammatic performs Azure sync programmatically without HTTP context.
// Used by cron scheduler and other non-HTTP callers.
func (h *AzureSyncHandler) SyncProgrammatic(ctx context.Context, regions []string) error {
	if len(regions) == 0 {
		var err error
		regions, err = h.resolveAzureRegions(ctx)
		if err != nil {
			return fmt.Errorf("failed to discover Azure regions: %w", err)
		}
	}

	h.log.InfoContext(ctx, "azure.sync.start", slog.Any("regions", regions))

	// Create ONE pricing version for all regions
	versionDate := time.Now().UTC().Truncate(24 * time.Hour)
	versionID, err := h.repo.CreatePricingVersion("azure", versionDate)
	if err != nil {
		return fmt.Errorf("create_version_failed: %w", err)
	}

	// Shared batch accumulator
	batch := NewBatchAccumulator(h.repo, versionID, h.config.BatchSize)
	now := time.Now().UTC()

	for _, region := range regions {
		if _, _, err := h.syncOne(ctx, region, versionID, batch, now); err != nil {
			h.log.ErrorContext(ctx, "azure.sync.item_error",
				slog.String("region", region),
				slog.String("error", err.Error()),
			)
		}
	}

	// Final flush
	if err := batch.Flush(ctx); err != nil {
		h.log.ErrorContext(ctx, "azure.sync.flush_error", slog.String("error", err.Error()))
	}

	// Commit version
	if err := h.repo.CommitPricingVersion(ctx, versionID, int64(batch.Total())); err != nil {
		return fmt.Errorf("commit_version_failed: %w", err)
	}

	h.log.InfoContext(ctx, "azure.sync.complete",
		slog.String("version_id", versionID),
		slog.Int("total_candidates", batch.Total()),
	)

	return nil
}
