package handlers

import (
	"context"

	"github.com/cost-engine/cost-engine/internal/database"
	"github.com/cost-engine/cost-engine/internal/pricing"
)

// BatchAccumulator accumulates price candidates in memory and flushes to database in batches.
// This provides significant performance improvements for large pricing data ingestion:
//   - Reduces database round-trips (1 insert per batch vs per record)
//   - Leverages PostgreSQL's bulk insert performance
//   - Minimizes transaction overhead
//   - Enables efficient streaming parser → batch → database pipeline
//
// Typical usage:
//
//	accumulator := NewBatchAccumulator(repo, versionID, 2000)
//	for candidate := range streamingParser {
//	    if err := accumulator.Add(ctx, candidate); err != nil {
//	        return err // Auto-flushes when batch size reached
//	    }
//	}
//	return accumulator.Flush(ctx) // Flush remaining candidates
//
// Performance characteristics:
//   - Batch size 2000: ~10x faster than individual inserts
//   - Batch size 5000: Diminishing returns, increased memory pressure
//   - Recommended: 1000-3000 depending on available memory
//
// Memory usage:
//   - Each PriceCandidate ≈ 200 bytes
//   - Batch size 2000 ≈ 400KB per accumulator
//   - Safe for multiple concurrent accumulators
type BatchAccumulator struct {
	repo      *database.Repository     // Database repository for bulk inserts
	versionID string                   // Pricing version ID for this ingestion run
	batchSize int                      // Number of candidates before auto-flush
	buffer    []pricing.PriceCandidate // In-memory buffer of pending candidates
	flushed   int                      // Total candidates already persisted
}

// NewBatchAccumulator creates a new batch accumulator with specified batch size.
// The buffer is pre-allocated to batchSize capacity to avoid repeated allocations.
//
// Parameters:
//
//	repo: Database repository for storing candidates
//	versionID: Pricing version ID to associate with all candidates
//	batchSize: Number of candidates before automatic flush (recommended: 1000-3000)
func NewBatchAccumulator(repo *database.Repository, versionID string, batchSize int) *BatchAccumulator {
	return &BatchAccumulator{
		repo:      repo,
		versionID: versionID,
		batchSize: batchSize,
		buffer:    make([]pricing.PriceCandidate, 0, batchSize), // Pre-allocate capacity
	}
}

// Add appends a candidate to the buffer and auto-flushes if batch size is reached.
// This method is safe to call in a streaming loop without manual flush management.
//
// Returns an error if the auto-flush fails (caller should handle and possibly retry).
func (b *BatchAccumulator) Add(ctx context.Context, candidate pricing.PriceCandidate) error {
	b.buffer = append(b.buffer, candidate)

	// Flush if batch size reached (automatic batching)
	if len(b.buffer) >= b.batchSize {
		return b.Flush(ctx)
	}

	return nil
}

// Flush persists all buffered candidates to the database in a single bulk insert.
// This method is idempotent - safe to call multiple times, even with empty buffer.
// The buffer is reset after successful flush, but capacity is preserved for reuse.
//
// Must be called at the end of ingestion to persist any remaining candidates
// that didn't fill a complete batch.
func (b *BatchAccumulator) Flush(ctx context.Context) error {
	if len(b.buffer) == 0 {
		return nil // No-op for empty buffer
	}

	// Store entire batch in single database operation
	if err := b.repo.StorePriceCandidates(ctx, b.versionID, b.buffer); err != nil {
		return err
	}

	b.flushed += len(b.buffer)
	b.buffer = b.buffer[:0] // Reset buffer length to 0, keep capacity
	return nil
}

// Total returns the total number of candidates accumulated (flushed + buffered).
// Useful for progress reporting during long-running ingestions.
func (b *BatchAccumulator) Total() int {
	return b.flushed + len(b.buffer)
}

// Flushed returns the number of candidates already persisted to database.
// Excludes candidates still in buffer awaiting flush.
func (b *BatchAccumulator) Flushed() int {
	return b.flushed
}
