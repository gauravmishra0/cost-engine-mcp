package handlers

import (
	"os"
	"strconv"
	"strings"
)

// IngestionConfig holds configuration for ingestion handlers.
type IngestionConfig struct {
	BatchSize          int      // Number of candidates to accumulate before flushing to DB
	StreamBufferKB     int      // Buffer size for streaming in KB
	AutoSyncRegions    []string // Default regions to sync if not specified
	AutoSyncServices   []string // Default services to sync (e.g., AmazonEC2)
	MaxConcurrentSyncs int      // Maximum concurrent region/service syncs
	EnableCache        bool     // Enable response caching for identical queries
	CacheTTLMinutes    int      // Cache TTL in minutes
}

// LoadIngestionConfig loads ingestion configuration from environment variables.
func LoadIngestionConfig() IngestionConfig {
	cfg := IngestionConfig{
		BatchSize:          2000,       // Default batch size
		StreamBufferKB:     64,         // Default 64KB buffer
		AutoSyncRegions:    []string{}, // empty = auto-discover per cloud provider
		AutoSyncServices:   []string{"AmazonEC2"},
		MaxConcurrentSyncs: 3,     // Default: 3 concurrent syncs
		EnableCache:        false, // Caching disabled by default
		CacheTTLMinutes:    60,    // Default: 1 hour cache
	}

	if batchSize := os.Getenv("INGEST_BATCH_SIZE"); batchSize != "" {
		if size, err := strconv.Atoi(batchSize); err == nil && size > 0 {
			cfg.BatchSize = size
		}
	}

	if bufferKB := os.Getenv("INGEST_STREAM_BUFFER_KB"); bufferKB != "" {
		if size, err := strconv.Atoi(bufferKB); err == nil && size > 0 {
			cfg.StreamBufferKB = size
		}
	}

	if maxConcurrent := os.Getenv("MAX_CONCURRENT_SYNCS"); maxConcurrent != "" {
		if max, err := strconv.Atoi(maxConcurrent); err == nil && max > 0 {
			cfg.MaxConcurrentSyncs = max
		}
	}

	if enableCache := os.Getenv("ENABLE_QUERY_CACHE"); enableCache == "true" {
		cfg.EnableCache = true
	}

	if cacheTTL := os.Getenv("CACHE_TTL_MINUTES"); cacheTTL != "" {
		if ttl, err := strconv.Atoi(cacheTTL); err == nil && ttl > 0 {
			cfg.CacheTTLMinutes = ttl
		}
	}

	if regions := os.Getenv("AUTO_SYNC_REGIONS"); regions != "" {
		cfg.AutoSyncRegions = strings.Split(regions, ",")
	}

	if services := os.Getenv("AUTO_SYNC_SERVICES"); services != "" {
		cfg.AutoSyncServices = strings.Split(services, ",")
	}

	return cfg
}

// sanitizeRegions cleans region strings that may carry JSON encoding artifacts.
// Swagger UI occasionally sends array fields as stringified JSON (e.g. `["us-east-1"]`)
// or with stray quotes/brackets. This strips all such noise so that region values
// like `["us-east-1"` or ` "us-west-2"]` become clean `us-east-1` / `us-west-2`.
func sanitizeRegions(regions []string) []string {
	clean := make([]string, 0, len(regions))
	for _, r := range regions {
		r = strings.TrimSpace(r)
		r = strings.TrimLeft(r, "[")
		r = strings.TrimRight(r, "]")
		r = strings.Trim(r, `"`)
		r = strings.TrimSpace(r)
		if r != "" {
			clean = append(clean, r)
		}
	}
	return clean
}
