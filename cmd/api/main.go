// Package main provides the entry point for the Cost Engine API server.
// This server handles cloud pricing ingestion from AWS, GCP, and Azure, provides cost resolution,
// and can run scheduled background syncs via cron.
//
// Features:
//   - RESTful API for pricing data ingestion and cost resolution
//   - PostgreSQL-backed pricing data storage with versioning
//   - Graceful shutdown with connection draining
//   - Optional startup sync for data warmup
//   - Configurable cron-based background sync for all clouds
//   - Docker secret support for sensitive credentials (GCP API key)
//   - Streaming JSON parsing for large AWS pricing files (3.5GB+)
//   - Batch database inserts with configurable sizes
//   - Request ID tracing for debugging
//
// Environment Variables:
//
//	Database:
//	  DB_HOST, DB_PORT, DB_USER, DB_PASSWORD, DB_NAME, DB_SSLMODE
//	Server:
//	  API_PORT - HTTP server port (default: 9090)
//	  LOG_LEVEL - debug|info|warn|error (default: info)
//	Credentials:
//	  GCP_API_KEY - Cloud Billing API key (or Docker secret at /run/secrets/gcp_api_key)
//	Sync:
//	  SYNC_ENABLED - Enable cron scheduler (default: false)
//	  SYNC_SCHEDULE - Cron expression (default: @daily)
//	  AWS_REGIONS, AZURE_REGIONS, GCP_REGIONS - Comma-separated region lists
//	  STARTUP_SYNC - Run sync on server start (default: false)
package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"strings"

	_ "github.com/cost-engine/cost-engine/docs" // Swagger generated docs

	"github.com/cost-engine/cost-engine/internal/api"
	"github.com/cost-engine/cost-engine/internal/api/handlers"
	"github.com/cost-engine/cost-engine/internal/database"
	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/robfig/cron/v3"
)

// @title Cost Engine API
// @version 2.0
// @description Multi-cloud pricing ingestion and cost resolution API for AWS, Azure, and GCP.
// @description
// @description ## Sync Endpoints
// @description All sync endpoints auto-discover regions when the `regions` field is omitted.
// @description Region resolution priority: request body → {CLOUD}_REGIONS env var → provider API discovery.
// @description
// @description ## Cost Resolution
// @description Query resolved prices via POST /v1/cost/resolve after syncing pricing data.

// @contact.name API Support
// @contact.email support@cost-engine.io

// @license.name MIT
// @license.url https://opensource.org/licenses/MIT

// @host localhost:9090
// @BasePath /v1

// main initializes the Cost Engine API server with the following sequence:
//  1. Load configuration from environment variables
//  2. Initialize structured logger
//  3. Load GCP credentials from Docker secrets or environment
//  4. Connect to PostgreSQL and initialize schema
//  5. Create repository and HTTP router
//  6. Start HTTP server with graceful shutdown support
//  7. Optionally run startup sync for data warmup
//  8. Optionally start cron scheduler for background syncs
//  9. Wait for termination signal (SIGINT/SIGTERM)
//  10. Perform graceful shutdown with 30s timeout
func main() {
	// Load configuration from environment variables.
	// Defaults are suitable for local development; production should override via docker-compose.
	dbHost := getEnv("DB_HOST", "localhost")
	dbPort := getEnvInt("DB_PORT", 5432)
	dbUser := getEnv("DB_USER", "postgres")
	dbPassword := getEnv("DB_PASSWORD", "postgres")
	dbName := getEnv("DB_NAME", "pricing")
	dbSSLMode := getEnv("DB_SSLMODE", "disable")
	apiPort := getEnv("API_PORT", "9090")

	// Initialize logger
	logLevel := logger.LevelInfo
	if getEnv("LOG_LEVEL", "info") == "debug" {
		logLevel = logger.LevelDebug
	}
	structLog := logger.New(logLevel)

	// Load GCP API Key with priority order: Docker Secret -> Env Var
	// This supports both production deployments (Docker secrets) and development (env vars).
	//
	// Priority:
	//   1. Docker secret at /run/secrets/gcp_api_key (recommended for production)
	//   2. Legacy file mount at /app/gcp_key.txt (backward compatibility)
	//   3. GCP_API_KEY environment variable (development/testing)
	//
	// The API key is required for accessing GCP Cloud Billing API to fetch pricing data.
	// Without it, GCP sync endpoints will return authentication errors.
	secretPath := "/run/secrets/gcp_api_key" // Standard Docker secret mount point
	if data, err := os.ReadFile(secretPath); err == nil {
		gcpAPIKey := strings.TrimSpace(string(data))
		if gcpAPIKey != "" {
			os.Setenv("GCP_API_KEY", gcpAPIKey)
		}
	} else {
		// Fallback for backward compatibility or custom mounts
		oldPath := "/app/gcp_key.txt"
		if data, err := os.ReadFile(oldPath); err == nil {
			os.Setenv("GCP_API_KEY", strings.TrimSpace(string(data)))
		}
	}

	gcpAPIKey := getEnv("GCP_API_KEY", "")
	if gcpAPIKey == "" {
		structLog.Warn("GCP_API_KEY is not set. GCP sync will fail.")
	}

	// Initialize database
	dbConfig := database.Config{
		Host:     dbHost,
		Port:     dbPort,
		User:     dbUser,
		Password: dbPassword,
		Database: dbName,
		SSLMode:  dbSSLMode,
	}

	db, err := database.New(dbConfig)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}
	defer db.Close()

	// Initialize database schema
	if err := database.InitializeDB(db); err != nil {
		log.Fatalf("Failed to initialize database schema: %v", err)
	}

	// Create repository
	repo := database.NewRepository(db)

	// Create router
	router := api.NewRouter(repo, structLog)

	// Create HTTP server with generous timeouts to handle long-running operations.
	// AWS pricing JSON can be 3.5GB+ and takes 10-20 minutes to stream and ingest.
	// Timeouts are set to 1 hour to accommodate:
	//   - Large AWS pricing file downloads (streaming)
	//   - Multi-region syncs across all clouds
	//   - Batch database inserts (2000 records/batch)
	//   - Full dynamic service discovery (200+ AWS services)
	srv := &http.Server{
		Addr:         ":" + apiPort,
		Handler:      router,
		ReadTimeout:  3600 * time.Second, // 1 hour for large AWS ingestion
		WriteTimeout: 3600 * time.Second,
		IdleTimeout:  3600 * time.Second,
	}

	// Graceful shutdown
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	// Start server in background
	go func() {
		structLog.InfoContext(ctx, "api.server.start",
			"port", apiPort,
			"swagger", fmt.Sprintf("http://localhost:%s/swagger/index.html", apiPort),
		)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server error: %v", err)
		}
	}()

	// Optional: Startup Sync (Warmup)
	// When STARTUP_SYNC=true, the server can trigger a data sync on startup to ensure
	// fresh pricing data is available immediately. This is useful for:
	//   - Container restarts in production
	//   - Cold starts after extended downtime
	//   - Initial deployment to populate empty database
	//
	// Note: Currently a placeholder; full implementation would call sync handlers directly.
	// For production, consider using /v1/ingest/{provider}/sync endpoints instead.
	if getEnv("STARTUP_SYNC", "false") == "true" {
		go func() {
			structLog.InfoContext(ctx, "api.startup_sync.initiating")
			// In a real scenario, this would trigger actual logic.
			// Currently simplified to avoid import cycles or duplicate logic.
			structLog.InfoContext(ctx, "api.startup_sync.available",
				"message", "Startup sync is configured. Use /v1/ingest/aws/sync to manual trigger if needed.",
			)
		}()
	}

	// ---------------------------------------------------------
	// CRON SCHEDULER FOR BACKGROUND PRICING SYNCS
	// ---------------------------------------------------------
	// When SYNC_ENABLED=true, a cron scheduler runs background pricing data syncs
	// across all configured cloud providers (AWS, GCP, Azure).
	//
	// Configuration:
	//   SYNC_ENABLED - Enable/disable scheduler (default: false)
	//   SYNC_SCHEDULE - Cron expression (default: @daily)
	//     Examples: "@daily", "@hourly", "0 0 * * *" (midnight), "0 */6 * * *" (every 6h)
	//   AWS_REGIONS - Comma-separated AWS regions (e.g., "us-east-1,us-west-2")
	//   AZURE_REGIONS - Comma-separated Azure regions (e.g., "eastus,westus2")
	//   GCP_REGIONS - Comma-separated GCP regions (e.g., "us-central1,us-east1")
	//
	// Sync Behavior:
	//   - Each cloud provider syncs in sequence (AWS -> Azure -> GCP)
	//   - Uses curated service lists by default (48 AWS, 36 GCP, all Azure)
	//   - Creates single pricing_version per provider per run
	//   - Failures are logged but don't block other providers
	//   - Runs in background, doesn't block HTTP server
	//
	// Architecture Note:
	//   Currently calls handler SyncProgrammatic methods directly. In a production
	//   refactor, extract sync logic into a shared service package to avoid tight
	//   coupling between cron scheduler and HTTP handlers.
	if getEnv("SYNC_ENABLED", "false") == "true" {
		schedule := getEnv("SYNC_SCHEDULE", "@daily")
		c := cron.New()

		_, err := c.AddFunc(schedule, func() {
			// Read cloud-specific region environment variables
			awsRegions := getEnv("AWS_REGIONS", "us-east-1")
			azureRegions := getEnv("AZURE_REGIONS", "eastus")
			gcpRegions := getEnv("GCP_REGIONS", "us-central1")

			structLog.InfoContext(context.Background(), "scheduler.job.start",
				"type", "daily_sync",
				"aws_regions", awsRegions,
				"azure_regions", azureRegions,
				"gcp_regions", gcpRegions,
			)

			syncCtx := context.Background()

			// 1. AWS Sync
			awsHandler := handlers.NewAWSSyncHandler(repo, structLog)
			awsRegionList := splitRegions(awsRegions)
			structLog.InfoContext(syncCtx, "scheduler.sync.aws", "status", "started", "regions", awsRegionList)
			awsErr := awsHandler.SyncProgrammatic(syncCtx, awsRegionList, []string{})
			if awsErr != nil {
				structLog.Error("scheduler.sync.aws.failed", "error", awsErr)
			} else {
				structLog.InfoContext(syncCtx, "scheduler.sync.aws", "status", "completed")
			}

			// 2. Azure Sync
			azureHandler := handlers.NewAzureSyncHandler(repo, structLog)
			azureRegionList := splitRegions(azureRegions)
			structLog.InfoContext(syncCtx, "scheduler.sync.azure", "status", "started", "regions", azureRegionList)
			azureErr := azureHandler.SyncProgrammatic(syncCtx, azureRegionList)
			if azureErr != nil {
				structLog.Error("scheduler.sync.azure.failed", "error", azureErr)
			} else {
				structLog.InfoContext(syncCtx, "scheduler.sync.azure", "status", "completed")
			}

			// 3. GCP Sync
			gcpHandler := handlers.NewGCPSyncHandler(repo, structLog)
			gcpRegionList := splitRegions(gcpRegions)
			structLog.InfoContext(syncCtx, "scheduler.sync.gcp", "status", "started", "regions", gcpRegionList)
			gcpErr := gcpHandler.SyncProgrammatic(syncCtx, gcpRegionList, []string{})
			if gcpErr != nil {
				structLog.Error("scheduler.sync.gcp.failed", "error", gcpErr)
			} else {
				structLog.InfoContext(syncCtx, "scheduler.sync.gcp", "status", "completed")
			}

			structLog.InfoContext(context.Background(), "scheduler.job.complete")
		})

		if err != nil {
			structLog.Error("scheduler.init.failed", "error", err)
		} else {
			c.Start()
			structLog.InfoContext(ctx, "scheduler.started", "schedule", schedule)
			defer c.Stop()
		}
	}

	// Wait for shutdown signal
	<-sigChan
	structLog.InfoContext(ctx, "api.server.shutdown")

	// Graceful shutdown with timeout
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("Server shutdown error: %v", err)
	}
}

// getEnv retrieves an environment variable or returns a default value if not set.
// Used throughout main for configuration with sensible defaults.
func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// getSecretOrEnv retrieves a value from a Docker secret file or falls back to
// an environment variable. Supports production secret management patterns.
//
// Priority: secretPath file -> envKey environment variable -> defaultValue
func getSecretOrEnv(secretPath, envKey, defaultValue string) string {
	// Try to read from Docker secret file first
	if data, err := os.ReadFile(secretPath); err == nil {
		return strings.TrimSpace(string(data))
	}

	// Fallback to environment variable
	return getEnv(envKey, defaultValue)
}

// getEnvInt retrieves an integer environment variable with fallback to default.
// Returns defaultValue if the environment variable is not set or cannot be parsed.
func getEnvInt(key string, defaultValue int) int {
	if value := os.Getenv(key); value != "" {
		var intVal int
		if _, err := fmt.Sscanf(value, "%d", &intVal); err == nil {
			return intVal
		}
	}
	return defaultValue
}

// splitRegions parses a comma-separated region string into a slice of trimmed region names.
// Empty regions and whitespace are filtered out.
//
// Example: "us-east-1, us-west-2 , " -> ["us-east-1", "us-west-2"]
func splitRegions(regions string) []string {
	if regions == "" {
		return []string{}
	}
	parts := strings.Split(regions, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}
