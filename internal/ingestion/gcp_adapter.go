package ingestion

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/cost-engine/cost-engine/internal/pricing"
)

// =============================================================================
// GCP INGESTER V2
// =============================================================================

// GCPIngesterV2 uses Phase A eligibility filtering with API key authentication.
type GCPIngesterV2 struct {
	httpClient   *http.Client
	apiKey       string
	targetRegion string
	serviceID    string // "6F81-5844-456A" for Compute Engine
	outputChan   chan *pricing.PriceCandidate
	errorChan    chan error
	log          *logger.Logger
}

// NewGCPIngesterV2 creates a new GCP ingester using Phase A.
func NewGCPIngesterV2(apiKey, targetRegion, serviceID string, log *logger.Logger) *GCPIngesterV2 {
	return &GCPIngesterV2{
		httpClient:   &http.Client{Timeout: 60 * time.Second},
		apiKey:       apiKey,
		targetRegion: targetRegion,
		serviceID:    serviceID,
		outputChan:   make(chan *pricing.PriceCandidate, 100000),
		errorChan:    make(chan error, 1),
		log:          log,
	}
}

// Ingest fetches GCP pricing and streams PriceCandidates through Phase A.
func (g *GCPIngesterV2) Ingest(ctx context.Context) (<-chan *pricing.PriceCandidate, <-chan error) {
	go func() {
		defer close(g.outputChan)
		defer close(g.errorChan)

		if err := g.fetch(ctx); err != nil {
			g.errorChan <- err
		}
	}()

	return g.outputChan, g.errorChan
}

func (g *GCPIngesterV2) fetch(ctx context.Context) error {
	g.log.InfoContext(ctx, "gcp.v2.fetch.start",
		slog.String("service", "pricing-ingestion"),
		slog.String("target_region", g.targetRegion),
		slog.String("service_id", g.serviceID),
	)

	totalEmitted := 0
	totalRejected := 0
	pageToken := ""

	for {
		skus, nextPageToken, err := g.fetchPage(ctx, pageToken)
		if err != nil {
			return fmt.Errorf("failed to fetch page: %w", err)
		}

		pageEmitted := 0
		pageRejected := 0

		for _, sku := range skus {
			// PHASE A: Eligibility filtering
			candidate, reason := pricing.FilterGCPRecord(sku, g.targetRegion)
			if candidate == nil {
				pageRejected++
				if pageRejected <= 3 || pageRejected%10000 == 0 {
					g.log.DebugContext(ctx, "gcp.v2.filter.reject",
						slog.String("sku_id", sku.SkuId),
						slog.String("reason", reason),
					)
				}
				continue
			}

			// Emit candidate
			g.outputChan <- candidate
			pageEmitted++
		}

		totalEmitted += pageEmitted
		totalRejected += pageRejected

		g.log.InfoContext(ctx, "gcp.v2.page.complete",
			slog.Int("page_emitted", pageEmitted),
			slog.Int("page_rejected", pageRejected),
			slog.Int("total_emitted", totalEmitted),
		)

		// Check for more pages
		if nextPageToken == "" {
			break
		}
		pageToken = nextPageToken
	}

	g.log.InfoContext(ctx, "gcp.v2.fetch.complete",
		slog.Int("total_emitted", totalEmitted),
		slog.Int("total_rejected", totalRejected),
	)

	return nil
}

func (g *GCPIngesterV2) fetchPage(ctx context.Context, pageToken string) ([]pricing.GCPRawSKU, string, error) {
	url := fmt.Sprintf("https://cloudbilling.googleapis.com/v1/services/%s/skus?key=%s", g.serviceID, g.apiKey)
	if pageToken != "" {
		url += "&pageToken=" + pageToken
	}

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, "", err
	}

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, "", fmt.Errorf("GCP API returned %d: %s", resp.StatusCode, string(body))
	}

	var response struct {
		Skus          []pricing.GCPRawSKU `json:"skus"`
		NextPageToken string              `json:"nextPageToken"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, "", fmt.Errorf("failed to decode response: %w", err)
	}

	return response.Skus, response.NextPageToken, nil
}
