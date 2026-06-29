package ingestion

import (
	"context"
	"encoding/json"

	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/cost-engine/cost-engine/internal/pricing"
)

// =============================================================================
// DEPRECATED: OLD AWS INGESTER (V1)
// =============================================================================
//
// This file contains the OLD AWS ingester which used the deprecated
// Normalizer-based filtering. It has been REPLACED by AWSIngesterV2
// in adapter.go which uses Phase A eligibility from pricing/eligibility.go.
//
// ALL FUNCTIONS IN THIS FILE WILL PANIC IF CALLED.
//
// NEW CODE PATH:
//   ingestion.AWSIngesterV2 → pricing.FilterAWSRecord → PriceCandidate
//
// =============================================================================

const AWSPricingURL = "https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonEC2/current/index.json"

// AWSIngester is DEPRECATED. Use AWSIngesterV2 instead.
type AWSIngester struct {
	normalizer *Normalizer
	outputChan chan *pricing.NormalizedPrice
	errorChan  chan error
	log        *logger.Logger
}

// NewAWSIngester is DEPRECATED.
//
// DEPRECATED: Use NewAWSIngesterV2 which uses Phase A eligibility from pricing/eligibility.go.
// This function panics to prevent accidental use of old code path.
func NewAWSIngester(normalizer *Normalizer, batchSize int, log *logger.Logger) *AWSIngester {
	panic("DEPRECATED: NewAWSIngester is disabled. Use NewAWSIngesterV2 with Phase A eligibility")
}

// Ingest is DEPRECATED.
//
// DEPRECATED: Use AWSIngesterV2.Ingest which uses Phase A eligibility.
// This method panics to prevent accidental use of old code path.
func (a *AWSIngester) Ingest(ctx context.Context) (<-chan *pricing.NormalizedPrice, <-chan error) {
	panic("DEPRECATED: AWSIngester.Ingest is disabled. Use AWSIngesterV2")
}

// skipJSONValue skips an entire JSON value (object, array, or scalar).
// Used by AWSIngesterV2 and kept here for compatibility.
func skipJSONValue(decoder *json.Decoder) error {
	t, err := decoder.Token()
	if err != nil {
		return err
	}

	// If not a container, we're done
	if t != json.Delim('{') && t != json.Delim('[') {
		return nil
	}

	// Track nesting depth
	depth := 1
	for depth > 0 {
		t, err := decoder.Token()
		if err != nil {
			return err
		}

		switch t {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
	}

	return nil
}
