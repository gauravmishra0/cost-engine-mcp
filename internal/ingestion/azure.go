package ingestion

import (
	"context"

	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/cost-engine/cost-engine/internal/pricing"
)

// =============================================================================
// DEPRECATED: OLD AZURE INGESTER (V1)
// =============================================================================
//
// This file contains the OLD Azure ingester which used the deprecated
// Normalizer-based filtering. It has been REPLACED by AzureIngesterV2
// in adapter.go which uses Phase A eligibility from pricing/eligibility.go.
//
// ALL FUNCTIONS IN THIS FILE WILL PANIC IF CALLED.
//
// NEW CODE PATH:
//   ingestion.AzureIngesterV2 → pricing.FilterAzureRecord → PriceCandidate
//
// =============================================================================

const (
	AzurePricingURL = "https://prices.azure.com/api/retail/prices"
	MaxRetries      = 3
)

// AzureIngester is DEPRECATED. Use AzureIngesterV2 instead.
type AzureIngester struct {
	normalizer *Normalizer
	outputChan chan *pricing.NormalizedPrice
	errorChan  chan error
	log        *logger.Logger
}

// NewAzureIngester is DEPRECATED.
//
// DEPRECATED: Use NewAzureIngesterV2 which uses Phase A eligibility from pricing/eligibility.go.
// This function panics to prevent accidental use of old code path.
func NewAzureIngester(normalizer *Normalizer, batchSize int, log *logger.Logger) *AzureIngester {
	panic("DEPRECATED: NewAzureIngester is disabled. Use NewAzureIngesterV2 with Phase A eligibility")
}

// Ingest is DEPRECATED.
//
// DEPRECATED: Use AzureIngesterV2.Ingest which uses Phase A eligibility.
// This method panics to prevent accidental use of old code path.
func (a *AzureIngester) Ingest(ctx context.Context) (<-chan *pricing.NormalizedPrice, <-chan error) {
	panic("DEPRECATED: AzureIngester.Ingest is disabled. Use AzureIngesterV2")
}
