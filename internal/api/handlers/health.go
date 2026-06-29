package handlers

import (
	"context"
	"net/http"

	"github.com/cost-engine/cost-engine/internal/database"
	"github.com/gin-gonic/gin"
)

// HealthHandler handles health check requests and provides system status information.
// This endpoint is typically used by:
//   - Container orchestration systems (Docker, Kubernetes) for liveness/readiness probes
//   - Load balancers for health monitoring
//   - Monitoring systems (Prometheus, Datadog, etc.)
//   - Developers for quick system status checks
//
// The health check includes:
//   - Database connectivity verification
//   - Latest pricing data version information
//   - Total number of ingested price records
type HealthHandler struct {
	repo *database.Repository // Database repository for health queries
}

// NewHealthHandler creates a new health handler with database repository.
func NewHealthHandler(repo *database.Repository) *HealthHandler {
	return &HealthHandler{repo: repo}
}

// HealthResponse represents the health check response payload.
// Returns basic status plus optional pricing metadata if database is healthy.
type HealthResponse struct {
	Status         string  `json:"status" example:"healthy"`                      // "healthy" or "unhealthy"
	LatestVersion  *string `json:"latest_version,omitempty" example:"2024-01-15"` // Latest pricing version date (YYYY-MM-DD)
	IngestedPrices *int64  `json:"ingested_prices,omitempty" example:"125000"`    // Total price records in database
}

// Handle processes health check requests and returns system status.
// Returns 200 OK if database is accessible and contains pricing data.
// Returns 503 Service Unavailable if database connection fails.
//
// Response includes:
//   - status: Always "healthy" if request succeeds
//   - latest_version: Date of most recent pricing data sync (if available)
//   - ingested_prices: Total number of price records in database (if available)
//
// This endpoint does not require authentication and has minimal overhead,
// making it suitable for frequent health checks by monitoring systems.
//
// @Summary Health check
// @Description Returns API health status and latest pricing version info
// @Tags health
// @Produce json
// @Success 200 {object} HealthResponse
// @Failure 503 {object} ErrorResponse
// @Router /health [get]
func (h *HealthHandler) Handle(c *gin.Context) {
	ctx := context.Background()

	// Try to get latest pricing version to verify database connectivity
	version, err := h.repo.GetLatestPricingVersion(ctx)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, ErrorResponse{
			Error:   "database_error",
			Message: "Failed to query database",
		})
		return
	}

	response := HealthResponse{
		Status: "healthy",
	}

	if version != nil {
		versionDate := version.VersionDate.Format("2006-01-02")
		response.LatestVersion = &versionDate
		response.IngestedPrices = version.IngestedRows
	}

	c.JSON(http.StatusOK, response)
}

// ErrorResponse represents an error response.
type ErrorResponse struct {
	Error   string `json:"error" example:"invalid_request"`
	Message string `json:"message" example:"Missing required field"`
}
