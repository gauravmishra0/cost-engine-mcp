package pricing

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// =============================================================================
// PHASE B: SELECTION
// =============================================================================
//
// This file implements the selection layer that chooses among eligible
// PriceCandidate records that share the same CanonicalKey.
//
// SELECTION RULE (NON-NEGOTIABLE):
//   Select the candidate with the LATEST effectiveDate.
//   NEVER select by lowest price.
//   NEVER select by any other criteria.
//
// RATIONALE:
//   - Cloud providers update prices over time
//   - The most recent effective date represents current pricing
//   - Selecting by price would mix intent categories (e.g., picking Spot as "cheapest")
//   - Deterministic selection ensures reproducible results
//
// =============================================================================

// PriceStore is the interface for retrieving price candidates.
// Phase B uses this to get candidates for selection.
type PriceCandidateStore interface {
	// GetCandidates returns ALL candidates matching the canonical key.
	// May return multiple candidates - selection logic picks one.
	GetCandidates(ctx context.Context, key CanonicalKey) ([]PriceCandidate, error)
}

// Selector implements Phase B selection logic.
type Selector struct {
	store PriceCandidateStore
}

// NewSelector creates a new selector with the given candidate store.
func NewSelector(store PriceCandidateStore) *Selector {
	return &Selector{store: store}
}

// Select retrieves candidates for the given key and selects one.
//
// SELECTION ALGORITHM:
//  1. Retrieve all candidates matching the canonical key
//  2. If no candidates, return nil (price not found)
//  3. If one candidate, return it
//  4. If multiple candidates, select by LATEST effectiveDate
//  5. If tie on effectiveDate, select by highest price (deterministic tiebreaker)
//
// The tiebreaker (step 5) ensures deterministic results when multiple records
// have the same effectiveDate. We use highest price as tiebreaker because:
//   - It's conservative (won't underestimate costs)
//   - It's deterministic (same input → same output)
//   - It's rare (same key + same date is unusual)
func (s *Selector) Select(ctx context.Context, key CanonicalKey) (*PriceCandidate, error) {
	candidates, err := s.store.GetCandidates(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("failed to get candidates for %s: %w", key.String(), err)
	}

	if len(candidates) == 0 {
		return nil, nil // No price found
	}

	// Single candidate - no selection needed
	if len(candidates) == 1 {
		result := candidates[0]
		return &result, nil
	}

	// Multiple candidates - select by LATEST effectiveDate
	// NEVER by lowest price
	selected := selectByLatestEffectiveDate(candidates)
	return &selected, nil
}

// selectByLatestEffectiveDate implements the core selection rule.
//
// RULE: Select candidate with the LATEST effectiveDate.
// TIEBREAKER: If dates are equal, select highest price (conservative, deterministic).
//
// This function is intentionally simple and explicit.
// Do not add optimizations, caching, or additional selection criteria.
func selectByLatestEffectiveDate(candidates []PriceCandidate) PriceCandidate {
	if len(candidates) == 0 {
		panic("selectByLatestEffectiveDate called with empty slice")
	}

	selected := candidates[0]

	for i := 1; i < len(candidates); i++ {
		candidate := candidates[i]

		// Primary criterion: LATEST effectiveDate
		if candidate.EffectiveDate.After(selected.EffectiveDate) {
			selected = candidate
			continue
		}

		// Tiebreaker: If same date, pick HIGHEST price (conservative)
		if candidate.EffectiveDate.Equal(selected.EffectiveDate) {
			if candidate.UnitPrice > selected.UnitPrice {
				selected = candidate
			}
		}
	}

	return selected
}

// =============================================================================
// IN-MEMORY CANDIDATE STORE
// =============================================================================
//
// Minimal implementation for wiring Phase A → Phase B without database.
// This is for testing and development only.
//
// Production should use a database-backed store with proper indexing.
// =============================================================================

// InMemoryCandidateStore stores candidates in memory, keyed by CanonicalKey.
// Thread-safe for concurrent read/write access.
type InMemoryCandidateStore struct {
	mu         sync.RWMutex
	candidates map[string][]PriceCandidate // key: CanonicalKey.String()
}

// NewInMemoryCandidateStore creates an empty in-memory store.
func NewInMemoryCandidateStore() *InMemoryCandidateStore {
	return &InMemoryCandidateStore{
		candidates: make(map[string][]PriceCandidate),
	}
}

// Add inserts a candidate into the store.
// Multiple candidates with the same canonical key are allowed.
func (s *InMemoryCandidateStore) Add(candidate PriceCandidate) {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := candidate.CanonicalKey.String()
	s.candidates[key] = append(s.candidates[key], candidate)
}

// AddAll inserts multiple candidates into the store.
func (s *InMemoryCandidateStore) AddAll(candidates []PriceCandidate) {
	for _, c := range candidates {
		s.Add(c)
	}
}

// GetCandidates returns all candidates matching the canonical key.
// Implements PriceCandidateStore interface.
func (s *InMemoryCandidateStore) GetCandidates(ctx context.Context, key CanonicalKey) ([]PriceCandidate, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	keyStr := key.String()
	candidates, exists := s.candidates[keyStr]
	if !exists {
		return nil, nil
	}

	// Return a copy to prevent mutation
	result := make([]PriceCandidate, len(candidates))
	copy(result, candidates)
	return result, nil
}

// Clear removes all candidates from the store.
func (s *InMemoryCandidateStore) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.candidates = make(map[string][]PriceCandidate)
}

// Count returns the total number of candidates in the store.
func (s *InMemoryCandidateStore) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()

	total := 0
	for _, candidates := range s.candidates {
		total += len(candidates)
	}
	return total
}

// =============================================================================
// PHASE A → PHASE B PIPELINE
// =============================================================================

// Pipeline wires Phase A (eligibility) to Phase B (selection).
type Pipeline struct {
	store    *InMemoryCandidateStore
	selector *Selector
}

// NewPipeline creates a new pipeline with in-memory storage.
func NewPipeline() *Pipeline {
	store := NewInMemoryCandidateStore()
	return &Pipeline{
		store:    store,
		selector: NewSelector(store),
	}
}

// IngestAzure processes Azure records through Phase A and stores eligible candidates.
// Returns the number of candidates stored.
func (p *Pipeline) IngestAzure(records []AzureRawRecord, targetRegion string) int {
	result := ProcessAzureRecords(records, targetRegion, currentTime())
	p.store.AddAll(result.Candidates)
	return len(result.Candidates)
}

// IngestAWS processes AWS records through Phase A and stores eligible candidates.
// Returns the number of candidates stored.
func (p *Pipeline) IngestAWS(records []AWSProductWithTerms, targetRegion string) int {
	result := ProcessAWSRecords(records, targetRegion)
	p.store.AddAll(result.Candidates)
	return len(result.Candidates)
}

// Select performs Phase B selection for the given canonical key.
// Returns nil if no matching price is found.
func (p *Pipeline) Select(ctx context.Context, key CanonicalKey) (*PriceCandidate, error) {
	return p.selector.Select(ctx, key)
}

// SelectByInstanceType is a convenience method for common VM lookups.
func (p *Pipeline) SelectByInstanceType(ctx context.Context, provider, region, instanceType string) (*PriceCandidate, error) {
	key := CanonicalKey{
		Provider:     provider,
		Region:       region,
		Service:      "compute",
		ResourceType: "vm",
		InstanceType: instanceType,
		BillingModel: "hourly",
		OS:           "linux",
	}
	return p.selector.Select(ctx, key)
}

// CandidateCount returns the total number of candidates in the store.
func (p *Pipeline) CandidateCount() int {
	return p.store.Count()
}

// Clear removes all candidates from the pipeline store.
func (p *Pipeline) Clear() {
	p.store.Clear()
}

// currentTime returns the current time. Extracted for testability.
var currentTime = func() time.Time {
	return time.Now()
}
