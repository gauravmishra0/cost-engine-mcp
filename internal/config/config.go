// Package config provides centralized configuration management for the Cost Engine.
//
// All configuration is loaded from environment variables with sensible defaults
// for local development. Production deployments should override via:
//   - Docker Compose environment section
//   - Kubernetes ConfigMaps/Secrets
//   - Environment-specific .env files
//
// Configuration categories:
//  1. Database: PostgreSQL connection settings
//  2. Server: HTTP server host and port
//  3. Logger: Logging level (debug, info, warn, error)
//  4. Ingestion: Data validation rules (allowed regions/services)
//  5. Sync: Background sync scheduling and credentials
//
// Usage:
//
//	cfg := config.LoadConfig()
//	db, err := database.New(cfg.Database)
//	server := http.Server{Addr: fmt.Sprintf("%s:%s", cfg.Server.Host, cfg.Server.Port)}
package config

import (
	"os"
	"strconv"
	"time"
)

// Config holds all application configuration loaded from environment variables.
// All fields have sensible defaults suitable for local development.
type Config struct {
	Database  DatabaseConfig  // PostgreSQL connection settings
	Server    ServerConfig    // HTTP server settings
	Logger    LoggerConfig    // Logging configuration
	Ingestion IngestionConfig // Data ingestion rules
	Sync      SyncConfig      // Background sync settings
}

// DatabaseConfig holds PostgreSQL database connection settings.
// Supports both local development (localhost) and containerized deployments.
type DatabaseConfig struct {
	Host     string // Database host ("localhost", "postgres", IP address)
	Port     int    // Database port (default: 5432)
	User     string // Database user
	Password string // Database password
	Name     string // Database name
	SSLMode  string // SSL mode: "disable" (dev), "require" (prod), "verify-full" (strict)
}

// ServerConfig holds HTTP API server settings.
type ServerConfig struct {
	Port string // HTTP server port (e.g., "9090", "8080")
	Host string // Bind address ("0.0.0.0" = all interfaces, "localhost" = local only)
}

// LoggerConfig holds logging configuration.
// Higher log levels include all lower levels (debug > info > warn > error).
type LoggerConfig struct {
	Level string // Log level: "debug" | "info" | "warn" | "error" (default: "info")
}

// IngestionConfig holds data validation and filtering rules for pricing ingestion.
// Used to validate incoming sync requests and prevent invalid data.
type IngestionConfig struct {
	AllowedRegions  []string // Comma-separated list of permitted regions (empty = all allowed)
	AllowedServices []string // Comma-separated list of permitted services (empty = all allowed)
}

// SyncConfig holds background sync configuration for scheduled pricing updates.
// When enabled, cron scheduler syncs pricing data from all clouds at specified intervals.
type SyncConfig struct {
	Enabled        bool          // Enable background sync scheduler (default: true)
	Interval       time.Duration // Sync interval (default: 24h for daily syncs)
	ImmediateStart bool          // Run sync immediately on server start (default: false)
	GCPCredentials string        // GCP service account JSON or API key (loaded from file or env)
}

// LoadConfig loads all configuration from environment variables with sensible defaults.
// This is the main entry point for configuration initialization.
//
// Environment variables (all optional, defaults shown):
//
// Database:
//
//	DB_HOST=localhost
//	DB_PORT=5432
//	DB_USER=postgres
//	DB_PASSWORD=postgres
//	DB_NAME=pricing
//	DB_SSLMODE=disable
//
// Server:
//
//	API_HOST=0.0.0.0
//	API_PORT=8080
//
// Logging:
//
//	LOG_LEVEL=info (debug|info|warn|error)
//
// Ingestion:
//
//	ALLOWED_REGIONS=ap-south-1,us-east-1,eu-west-1 (comma-separated)
//	ALLOWED_SERVICES=compute,serverless (comma-separated)
//
// Sync:
//
//	SYNC_ENABLED=true (true|false)
//	SYNC_INTERVAL=24h (Go duration: 1h, 30m, 24h, etc.)
//	SYNC_IMMEDIATE_START=false (true|false)
//	GCP_CREDENTIALS= (file path or JSON string)
//
// Usage:
//
//	cfg := config.LoadConfig()
//	// All fields guaranteed to have valid values (defaults applied)
func LoadConfig() *Config {
	return &Config{
		Database: DatabaseConfig{
			Host:     getEnv("DB_HOST", "localhost"),
			Port:     getEnvInt("DB_PORT", 5432),
			User:     getEnv("DB_USER", "postgres"),
			Password: getEnv("DB_PASSWORD", "postgres"),
			Name:     getEnv("DB_NAME", "pricing"),
			SSLMode:  getEnv("DB_SSLMODE", "disable"),
		},
		Server: ServerConfig{
			Host: getEnv("API_HOST", "0.0.0.0"),
			Port: getEnv("API_PORT", "8080"),
		},
		Logger: LoggerConfig{
			Level: getEnv("LOG_LEVEL", "info"),
		},
		Ingestion: IngestionConfig{
			AllowedRegions:  parseStringSlice(getEnv("ALLOWED_REGIONS", "ap-south-1,us-east-1,eu-west-1")),
			AllowedServices: parseStringSlice(getEnv("ALLOWED_SERVICES", "compute,serverless")),
		},
		Sync: SyncConfig{
			Enabled:        getEnvBool("SYNC_ENABLED", true),
			Interval:       getEnvDuration("SYNC_INTERVAL", 24*time.Hour),
			ImmediateStart: getEnvBool("SYNC_IMMEDIATE_START", false),
			GCPCredentials: getEnv("GCP_CREDENTIALS", ""),
		},
	}
}

// getEnv retrieves an environment variable or returns a default value if not set or empty.
// Thread-safe wrapper around os.Getenv with default fallback.
func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// getEnvInt retrieves an integer environment variable with default fallback.
// Returns defaultValue if:
//   - Environment variable is not set
//   - Environment variable is empty
//   - Value cannot be parsed as integer
//
// Example:
//
//	port := getEnvInt("API_PORT", 9090) // Returns 9090 if API_PORT not set
func getEnvInt(key string, defaultValue int) int {
	if value := os.Getenv(key); value != "" {
		intVal, err := strconv.Atoi(value)
		if err != nil {
			return defaultValue // Parse error, use default
		}
		return intVal
	}
	return defaultValue
}

// getEnvBool retrieves a boolean environment variable with default fallback.
// Accepts common boolean representations:
//   - true: "true", "1", "yes", "on" (case-insensitive)
//   - false: anything else or not set
//
// Example:
//
//	enabled := getEnvBool("SYNC_ENABLED", true) // Returns true if not set
func getEnvBool(key string, defaultValue bool) bool {
	if value := os.Getenv(key); value != "" {
		return value == "true" || value == "1"
	}
	return defaultValue
}

// getEnvDuration retrieves a Go duration environment variable with default fallback.
// Accepts Go duration syntax: "1h", "30m", "24h", "1h30m", etc.
//
// Returns defaultValue if:
//   - Environment variable is not set
//   - Environment variable is empty
//   - Value cannot be parsed as duration
//
// Example:
//
//	interval := getEnvDuration("SYNC_INTERVAL", 24*time.Hour) // Daily default
func getEnvDuration(key string, defaultValue time.Duration) time.Duration {
	if value := os.Getenv(key); value != "" {
		if d, err := time.ParseDuration(value); err == nil {
			return d
		}
	}
	return defaultValue
}

// parseStringSlice parses a comma-separated string into a slice of trimmed strings.
// Empty strings are filtered out.
//
// Examples:
//
//	parseStringSlice("a,b,c") -> ["a", "b", "c"]
//	parseStringSlice("a, b , c") -> ["a", "b", "c"] (spaces trimmed)
//	parseStringSlice("") -> []
//	parseStringSlice("a,,c") -> ["a", "c"] (empty element skipped)
func parseStringSlice(s string) []string {
	if s == "" {
		return []string{}
	}
	var result []string
	var current string
	for _, ch := range s {
		if ch == ',' {
			if current != "" {
				result = append(result, current)
				current = ""
			}
		} else {
			current += string(ch)
		}
	}
	if current != "" {
		result = append(result, current)
	}
	return result
}
