package ingestion

import (
	"context"

	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/cost-engine/cost-engine/internal/pricing"
)

// =============================================================================
// DEPRECATED: GCP INGESTER
// =============================================================================
//
// GCP is NOT SUPPORTED in v1. This file is disabled.
//
// The v1 pricing engine focuses on:
//   - AWS EC2 (On-Demand, Linux, Shared tenancy)
//   - Azure VMs (Consumption, Linux)
//
// GCP support may be added in a future version.
// =============================================================================

const (
	// GCP Cloud Billing API endpoint (disabled)
	GCPComputeServiceURL   = "https://cloudbilling.googleapis.com/v1/services/6F81-5844-456A/skus"
	GCPFunctionsServiceURL = "https://cloudbilling.googleapis.com/v1/services/95FF-2EF5-5EA1/skus"
)

// GCPIngester is DEPRECATED and disabled in v1.
type GCPIngester struct {
	normalizer  *Normalizer
	outputChan  chan *pricing.NormalizedPrice
	errorChan   chan error
	credentials []byte
	log         *logger.Logger
}

// NewGCPIngester is DEPRECATED.
//
// DEPRECATED: GCP is not supported in v1.
// This function panics to prevent accidental use.
func NewGCPIngester(normalizer *Normalizer, credentialsJSON []byte, batchSize int, log *logger.Logger) *GCPIngester {
	panic("DEPRECATED: GCP is not supported in v1. Use AzureIngesterV2 or AWSIngesterV2")
}

// Ingest is DEPRECATED.
//
// DEPRECATED: GCP is not supported in v1.
// This method panics to prevent accidental use.
func (g *GCPIngester) Ingest(ctx context.Context) (<-chan *pricing.NormalizedPrice, <-chan error) {
	panic("DEPRECATED: GCP is not supported in v1")
}
