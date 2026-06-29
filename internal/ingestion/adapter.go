package ingestion

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/cost-engine/cost-engine/internal/pricing"
)

// =============================================================================
// PHASE A INGESTION ADAPTER
// =============================================================================
//
// This adapter replaces the old normalizer-based ingestion with the new
// Phase A eligibility filtering from pricing/eligibility.go.
//
// OLD PATH (DISABLED):
//   Raw API → Normalizer.Filter* → NormalizedPrice
//
// NEW PATH:
//   Raw API → pricing.FilterAzureRecord / pricing.FilterAWSRecord → PriceCandidate
//
// Phase B (selection) happens at QUERY TIME, not during ingestion.
// =============================================================================

// AzureIngesterV2 uses Phase A eligibility filtering.
type AzureIngesterV2 struct {
	httpClient   *http.Client
	targetRegion string
	outputChan   chan *pricing.PriceCandidate
	errorChan    chan error
	log          *logger.Logger
}

// NewAzureIngesterV2 creates a new Azure ingester using Phase A.
func NewAzureIngesterV2(targetRegion string, log *logger.Logger) *AzureIngesterV2 {
	return &AzureIngesterV2{
		httpClient:   &http.Client{Timeout: 60 * time.Second},
		targetRegion: targetRegion,
		outputChan:   make(chan *pricing.PriceCandidate, 100000),
		errorChan:    make(chan error, 1),
		log:          log,
	}
}

// Ingest fetches Azure pricing and streams PriceCandidates through Phase A.
func (a *AzureIngesterV2) Ingest(ctx context.Context) (<-chan *pricing.PriceCandidate, <-chan error) {
	go func() {
		defer close(a.outputChan)
		defer close(a.errorChan)

		if err := a.fetch(ctx); err != nil {
			a.errorChan <- err
		}
	}()

	return a.outputChan, a.errorChan
}

func (a *AzureIngesterV2) fetch(ctx context.Context) error {
	now := time.Now().UTC()
	pageNum := 0
	totalEmitted := 0
	totalRejected := 0

	a.log.InfoContext(ctx, "azure.v2.fetch.start",
		slog.String("service", "pricing-ingestion"),
		slog.String("target_region", a.targetRegion),
	)

	// CRITICAL: filter server-side by region. The Azure retail price list is global
	// (millions of SKUs across all regions); without this filter the paginator never
	// completes for a single region, silently dropping many SKUs (e.g. Standard_D4s_v3,
	// P1v3, full vCore tiers). Filtering by armRegionName reduces it to ~tens of
	// thousands so the sync finishes and captures every SKU for the region.
	filter := fmt.Sprintf("armRegionName eq '%s'", a.targetRegion)
	nextURL := AzurePricingURL + "?$filter=" + url.QueryEscape(filter)

	for {
		pageNum++

		body, err := a.fetchPage(ctx, nextURL)
		if err != nil {
			return fmt.Errorf("failed to fetch page %d: %w", pageNum, err)
		}

		// Parse response
		var response struct {
			Items        []json.RawMessage `json:"Items"`
			NextPageLink string            `json:"NextPageLink"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			return fmt.Errorf("failed to parse page %d: %w", pageNum, err)
		}

		pageEmitted := 0
		pageRejected := 0

		for _, rawItem := range response.Items {
			// Parse raw item into AzureRawRecord for Phase A
			var record pricing.AzureRawRecord
			if err := json.Unmarshal(rawItem, &record); err != nil {
				pageRejected++
				continue
			}

			// PHASE A: Eligibility filtering (from pricing/eligibility.go)
			candidate, reason := pricing.FilterAzureRecord(record, a.targetRegion, now)
			if candidate == nil {
				pageRejected++
				// Log sample rejections for debugging
				if pageRejected <= 3 || pageRejected%10000 == 0 {
					a.log.DebugContext(ctx, "azure.v2.filter.reject",
						slog.String("meter_id", record.MeterId),
						slog.String("reason", reason),
					)
				}
				continue
			}

			// Emit candidate (Phase B selection happens at query time)
			a.outputChan <- candidate
			pageEmitted++
		}

		totalEmitted += pageEmitted
		totalRejected += pageRejected

		a.log.InfoContext(ctx, "azure.v2.page.complete",
			slog.Int("page", pageNum),
			slog.Int("page_emitted", pageEmitted),
			slog.Int("page_rejected", pageRejected),
			slog.Int("total_emitted", totalEmitted),
		)

		// Check for more pages. NextPageLink is a full URL that already carries the
		// $filter + $skip, so we follow it directly rather than reconstructing it.
		if response.NextPageLink == "" || len(response.Items) == 0 {
			break
		}
		nextURL = response.NextPageLink
	}

	a.log.InfoContext(ctx, "azure.v2.fetch.complete",
		slog.Int("total_emitted", totalEmitted),
		slog.Int("total_rejected", totalRejected),
		slog.Int("pages", pageNum),
	)

	return nil
}

func (a *AzureIngesterV2) fetchPage(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("Azure API returned %d: %s", resp.StatusCode, string(body))
	}

	return io.ReadAll(resp.Body)
}

// =============================================================================
// AWS INGESTER V2
// =============================================================================

// AWSIngesterV2 uses Phase A eligibility filtering.
type AWSIngesterV2 struct {
	httpClient   *http.Client
	targetRegion string
	outputChan   chan *pricing.PriceCandidate
	errorChan    chan error
	log          *logger.Logger
}

// NewAWSIngesterV2 creates a new AWS ingester using Phase A.
func NewAWSIngesterV2(targetRegion string, log *logger.Logger) *AWSIngesterV2 {
	return &AWSIngesterV2{
		httpClient:   &http.Client{}, // No timeout - large file
		targetRegion: targetRegion,
		outputChan:   make(chan *pricing.PriceCandidate, 100000),
		errorChan:    make(chan error, 1),
		log:          log,
	}
}

// Ingest fetches AWS pricing and streams PriceCandidates through Phase A.
func (a *AWSIngesterV2) Ingest(ctx context.Context) (<-chan *pricing.PriceCandidate, <-chan error) {
	go func() {
		defer close(a.outputChan)
		defer close(a.errorChan)

		if err := a.fetch(ctx); err != nil {
			a.errorChan <- err
		}
	}()

	return a.outputChan, a.errorChan
}

// IngestFromReader applies Phase A filtering to an already-fetched io.Reader.
// Use this when the caller has already fetched the pricing data (e.g., with
// custom URL fallback logic). The returned channels are freshly allocated so
// a single AWSIngesterV2 instance can be reused across multiple calls.
func (a *AWSIngesterV2) IngestFromReader(ctx context.Context, reader io.Reader) (<-chan *pricing.PriceCandidate, <-chan error) {
	candidateChan := make(chan *pricing.PriceCandidate, 100_000)
	errChan := make(chan error, 1)
	a.outputChan = candidateChan
	go func() {
		defer close(candidateChan)
		defer close(errChan)
		if err := a.streamParse(ctx, reader); err != nil {
			errChan <- err
		}
	}()
	return candidateChan, errChan
}

func (a *AWSIngesterV2) fetch(ctx context.Context) error {
	a.log.InfoContext(ctx, "aws.v2.fetch.start",
		slog.String("service", "pricing-ingestion"),
		slog.String("target_region", a.targetRegion),
	)

	req, err := http.NewRequestWithContext(ctx, "GET", AWSPricingURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("failed to fetch AWS pricing: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("AWS API returned %d: %s", resp.StatusCode, string(body))
	}

	return a.streamParse(ctx, resp.Body)
}

func (a *AWSIngesterV2) streamParse(ctx context.Context, reader io.Reader) error {
	decoder := json.NewDecoder(reader)
	decoder.UseNumber()

	// Expect opening brace
	if _, err := decoder.Token(); err != nil {
		return fmt.Errorf("failed to read opening brace: %w", err)
	}

	// Collect products first, then process terms
	products := make(map[string]*awsProductV2)
	totalEmitted := 0
	totalRejected := 0

	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("failed to read key: %w", err)
		}

		key, ok := keyToken.(string)
		if !ok {
			continue
		}

		switch key {
		case "products":
			a.log.InfoContext(ctx, "aws.v2.products.start")
			count, err := a.collectProducts(decoder, products)
			if err != nil {
				return err
			}
			a.log.InfoContext(ctx, "aws.v2.products.complete",
				slog.Int("count", count),
			)

		case "terms":
			a.log.InfoContext(ctx, "aws.v2.terms.start")
			emitted, rejected, err := a.processTerms(ctx, decoder, products)
			if err != nil {
				return err
			}
			totalEmitted = emitted
			totalRejected = rejected
			a.log.InfoContext(ctx, "aws.v2.terms.complete",
				slog.Int("emitted", emitted),
				slog.Int("rejected", rejected),
			)

		default:
			if err := skipJSONValue(decoder); err != nil {
				return err
			}
		}
	}

	a.log.InfoContext(ctx, "aws.v2.fetch.complete",
		slog.Int("total_emitted", totalEmitted),
		slog.Int("total_rejected", totalRejected),
	)

	return nil
}

type awsProductV2 struct {
	SKU           string
	ProductFamily string
	Attributes    map[string]any
}

func (a *AWSIngesterV2) collectProducts(decoder *json.Decoder, products map[string]*awsProductV2) (int, error) {
	// Expect opening brace
	if _, err := decoder.Token(); err != nil {
		return 0, err
	}

	count := 0
	for decoder.More() {
		skuToken, err := decoder.Token()
		if err != nil {
			return count, err
		}

		sku, ok := skuToken.(string)
		if !ok {
			continue
		}

		var product awsProductV2
		if err := decoder.Decode(&product); err != nil {
			count++
			continue
		}
		product.SKU = sku

		// Pre-filter by region to save memory.
		// AmazonEC2 has ~700k products globally. Storing all in a map is memory intensive.
		if product.Attributes != nil {
			if location, ok := product.Attributes["location"].(string); ok {
				if pricing.AWSRegionMapping(location) == a.targetRegion {
					products[sku] = &product
				}
			}
		}
		count++
	}

	// Consume closing brace
	decoder.Token()
	return count, nil
}

func (a *AWSIngesterV2) processTerms(ctx context.Context, decoder *json.Decoder, products map[string]*awsProductV2) (int, int, error) {
	// Expect opening brace
	if _, err := decoder.Token(); err != nil {
		return 0, 0, err
	}

	emitted := 0
	rejected := 0

	for decoder.More() {
		termTypeToken, err := decoder.Token()
		if err != nil {
			return emitted, rejected, err
		}

		termType, ok := termTypeToken.(string)
		if !ok {
			if err := skipJSONValue(decoder); err != nil {
				return emitted, rejected, err
			}
			continue
		}

		if termType == "OnDemand" {
			e, r, err := a.processOnDemandTerms(ctx, decoder, products)
			if err != nil {
				return emitted, rejected, err
			}
			emitted = e
			rejected = r
		} else {
			// Skip Reserved, etc.
			if err := skipJSONValue(decoder); err != nil {
				return emitted, rejected, err
			}
		}
	}

	return emitted, rejected, nil
}

func (a *AWSIngesterV2) processOnDemandTerms(ctx context.Context, decoder *json.Decoder, products map[string]*awsProductV2) (int, int, error) {
	// Expect opening brace
	if _, err := decoder.Token(); err != nil {
		return 0, 0, err
	}

	emitted := 0
	rejected := 0

	for decoder.More() {
		skuToken, err := decoder.Token()
		if err != nil {
			return emitted, rejected, err
		}

		sku, ok := skuToken.(string)
		if !ok {
			if err := skipJSONValue(decoder); err != nil {
				return emitted, rejected, err
			}
			continue
		}

		// Look up product
		product, exists := products[sku]
		if !exists {
			if err := skipJSONValue(decoder); err != nil {
				return emitted, rejected, err
			}
			rejected++
			continue
		}

		// Decode terms for this SKU
		var termsMap map[string]json.RawMessage
		if err := decoder.Decode(&termsMap); err != nil {
			rejected++
			continue
		}

		// Convert to AWSRawTerms format for Phase A
		var terms []pricing.AWSRawTerms
		for _, rawTerm := range termsMap {
			var term pricing.AWSRawTerms
			if err := json.Unmarshal(rawTerm, &term); err != nil {
				continue
			}
			terms = append(terms, term)
		}

		// Build combined record for Phase A
		record := pricing.AWSProductWithTerms{
			Product: pricing.AWSRawProduct{
				SKU:           product.SKU,
				ProductFamily: product.ProductFamily,
				Attributes:    product.Attributes,
			},
			Terms: terms,
		}

		// PHASE A: Eligibility filtering (from pricing/eligibility.go)
		candidate, reason := pricing.FilterAWSRecord(record, a.targetRegion)
		if candidate == nil {
			rejected++
			if rejected <= 5 || rejected%10000 == 0 {
				a.log.DebugContext(ctx, "aws.v2.filter.reject",
					slog.String("sku", sku),
					slog.String("reason", reason),
				)
			}
			continue
		}

		// Emit candidate (Phase B selection happens at query time)
		a.outputChan <- candidate
		emitted++

		if emitted%1000 == 0 {
			a.log.InfoContext(ctx, "aws.v2.emit.progress",
				slog.Int("emitted", emitted),
				slog.Int("rejected", rejected),
			)
		}
	}

	return emitted, rejected, nil
}

// =============================================================================
// HELPER: Convert PriceCandidate to database.Price
// =============================================================================

// CandidateToDBPrice converts a PriceCandidate to database.Price format.
// This is used when persisting Phase A results to the database.
func CandidateToDBPrice(c *pricing.PriceCandidate, versionID string) map[string]any {
	// Build attributes including effective_date for Phase B selection
	attrs := make(map[string]any)
	for k, v := range c.SourceAttributes {
		attrs[k] = v
	}
	attrs["effective_date"] = c.EffectiveDate.Format(time.RFC3339)
	attrs["source_sku"] = c.SourceSKU
	attrs["os"] = c.OS

	return map[string]any{
		"pricing_version_id": versionID,
		"provider":           c.Provider,
		"service":            c.Service,
		"resource_type":      c.ResourceType,
		"billing_model":      c.BillingModel,
		"region":             c.Region,
		"sku":                c.InstanceType, // Use InstanceType as SKU (armSkuName for Azure, instanceType for AWS)
		"unit":               c.Unit,
		"unit_price":         c.UnitPrice,
		"currency":           c.Currency,
		"attributes":         attrs,
	}
}
