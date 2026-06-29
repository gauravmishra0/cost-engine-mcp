// Package handlers provides HTTP request handlers for the Cost Engine API.
// Handlers are organized by functionality:
//   - resolve_cost.go: Cost calculation and resolution
//   - health.go: Health checks and status endpoints
//   - batch.go: Batch processing utilities
//   - aws_sync.go, gcp_sync.go, azure_sync.go: Cloud-specific pricing data ingestion
//   - config.go: Configuration loading and management
package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/cost-engine/cost-engine/internal/database"
	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/cost-engine/cost-engine/internal/pricing"
	"github.com/gin-gonic/gin"
)

// ResolveCostHandler handles cost resolution requests for cloud resources.
// It queries the pricing database and applies selection logic to determine
// the best price candidate for a given resource configuration.
//
// The handler supports:
//   - Single resource cost calculations
//   - Batch processing for multiple resources
//   - Multiple cloud providers (AWS, GCP, Azure)
//   - Various resource types (compute, database, storage, serverless)
//   - Flexible billing models (hourly, monthly, usage-based)
type ResolveCostHandler struct {
	repo *database.Repository // Database repository for price lookups
	log  *logger.Logger       // Structured logger for debugging
}

// NewResolveCostHandler creates a new cost resolution handler with dependencies.
func NewResolveCostHandler(repo *database.Repository, log *logger.Logger) *ResolveCostHandler {
	return &ResolveCostHandler{repo: repo, log: log}
}

// ResolveCostRequest represents the cost resolution request payload.
// All fields are required and validated by Gin's binding tags.
//
// Supported providers: aws, gcp, azure
// Supported services: compute, database, storage, serverless
// Supported resource_types: vm, db, blob, function
// Supported billing_models: hourly, monthly, usage-based
type ResolveCostRequest struct {
	Provider     string  `json:"provider" binding:"required" example:"aws"`            // Cloud provider (aws, gcp, azure)
	Region       string  `json:"region" binding:"required" example:"us-east-1"`        // Cloud region
	Service      string  `json:"service" binding:"required" example:"compute"`         // Service category
	ResourceType string  `json:"resource_type" binding:"required" example:"vm"`        // Resource type within service
	InstanceType string  `json:"instance_type" binding:"required" example:"t3.medium"` // Specific SKU/instance type
	BillingModel string  `json:"billing_model" binding:"required" example:"hourly"`    // Pricing model
	OS           string  `json:"os" binding:"required" example:"linux"`                // Operating system (linux, windows)
	Quantity     int     `json:"quantity" binding:"required" example:"3"`              // Number of units
	Hours        float64 `json:"hours" binding:"required" example:"720"`               // Usage hours (730 = full month)
}

// ResolveCostResponse represents the cost resolution response with calculated costs.
// Includes both unit pricing and total costs for the requested quantity and usage.
type ResolveCostResponse struct {
	Provider       string  `json:"provider" example:"aws"`                          // Cloud provider
	Region         string  `json:"region" example:"us-east-1"`                      // Cloud region
	Service        string  `json:"service" example:"compute"`                       // Service category
	ResourceType   string  `json:"resource_type" example:"vm"`                      // Resource type
	InstanceType   string  `json:"instance_type" example:"t3.medium"`               // Specific SKU
	OS             string  `json:"os" example:"linux"`                              // Operating system
	UnitPrice      float64 `json:"unit_price" example:"0.0416"`                     // Price per unit per hour (USD)
	Hours          float64 `json:"hours" example:"720"`                             // Usage hours
	Quantity       int     `json:"quantity" example:"3"`                            // Number of units
	CostPerUnit    float64 `json:"cost_per_unit" example:"29.952"`                  // Total cost for one unit over hours
	TotalCost      float64 `json:"total_cost" example:"89.856"`                     // Total cost for all units (quantity × cost_per_unit)
	Currency       string  `json:"currency" example:"USD"`                          // Currency code
	EffectiveDate  string  `json:"effective_date" example:"2024-01-15T00:00:00Z"`   // Pricing effective date
	SelectionLogic string  `json:"selection_logic" example:"latest_effective_date"` // How the price was selected
}

// BatchResolveRequest represents a list of cost resolution requests for batch processing.
// Useful for calculating costs for multiple resources in a single API call.
type BatchResolveRequest struct {
	Requests []ResolveCostRequest `json:"requests" binding:"required,gt=0"` // Must contain at least one request
}

// BatchResolveResponse represents the results of a batch cost resolution.
// Contains successful results and any errors encountered during processing.
type BatchResolveResponse struct {
	Results []ResolveCostResponse `json:"results"`          // Successful cost calculations
	Errors  []BatchError          `json:"errors,omitempty"` // Errors for specific requests (if any)
}

// BatchError represents an error for a specific index in a batch request.
// Allows partial success - some requests can succeed while others fail.
type BatchError struct {
	Index   int    `json:"index"`   // Index in the original requests array
	Error   string `json:"error"`   // Error code (e.g., "no_price_found")
	Message string `json:"message"` // Human-readable error message
}

// Handle godoc
// @Summary Resolve cost for cloud resources
// @Description Resolves cost using Phase B selection logic (latest effectiveDate).
// @Description Now supports VMs, Serverless (Lambda/Functions), and Databases.
// @Description
// @Description **Phase B (Resolution)**: Selects the best price from stored candidates:
// @Description 1. Build CanonicalKey from request parameters
// @Description 2. Query all matching PriceCandidates from database
// @Description 3. Select candidate with latest effectiveDate (using selector.Select)
// @Description 4. Compute total cost = unitPrice × hours × quantity
// @Description
// @Description **Selection Logic**:
// @Description - ONLY uses latest effectiveDate
// @Description - Does NOT compare prices by value
// @Description - Deterministic and explainable
// @Description
// @Description **Unsupported**:
// @Description - Spot instances
// @Description - Reserved instances
// @Description - Savings Plans
// @Tags cost
// @Accept json
// @Produce json
// @Param request body ResolveCostRequest true "Cost resolution parameters"
// @Success 200 {object} ResolveCostResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /cost/resolve [post]
func (h *ResolveCostHandler) Handle(c *gin.Context) {
	ctx := context.Background()

	var req ResolveCostRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Error:   "invalid_request",
			Message: fmt.Sprintf("Invalid request body: %v", err),
		})
		return
	}

	h.log.InfoContext(ctx, "cost.resolve.start",
		slog.String("provider", req.Provider),
		slog.String("region", req.Region),
		slog.String("service", req.Service),
		slog.String("resource_type", req.ResourceType),
		slog.String("instance_type", req.InstanceType),
	)

	// Build CanonicalKey
	key := pricing.CanonicalKey{
		Provider:     req.Provider,
		Region:       req.Region,
		Service:      req.Service,
		ResourceType: req.ResourceType,
		InstanceType: req.InstanceType,
		BillingModel: req.BillingModel,
		OS:           req.OS,
	}

	// Create selector with database store
	store := database.NewPriceCandidateStore(h.repo)
	selector := pricing.NewSelector(store)

	// PHASE B: Select best candidate using latest effectiveDate
	candidate, err := selector.Select(ctx, key)
	if err != nil {
		h.log.ErrorContext(ctx, "cost.resolve.select_error",
			slog.String("error", err.Error()),
			slog.String("key", key.String()),
		)
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Error:   "internal_error",
			Message: "Error looking up price candidate",
		})
		return
	}

	if candidate == nil {
		h.log.InfoContext(ctx, "cost.resolve.not_found",
			slog.String("key", key.String()),
		)
		c.JSON(http.StatusNotFound, ErrorResponse{
			Error:   "price_not_found",
			Message: fmt.Sprintf("No eligible price candidate found for %s", key.String()),
		})
		return
	}

	// Compute total cost
	costPerUnit := candidate.UnitPrice * req.Hours
	totalCost := costPerUnit * float64(req.Quantity)

	h.log.InfoContext(ctx, "cost.resolve.complete",
		slog.String("instance_type", req.InstanceType),
		slog.Float64("unit_price", candidate.UnitPrice),
		slog.Float64("total_cost", totalCost),
		slog.String("effective_date", candidate.EffectiveDate.Format("2006-01-02")),
	)

	c.JSON(http.StatusOK, ResolveCostResponse{
		Provider:       req.Provider,
		Region:         req.Region,
		Service:        req.Service,
		ResourceType:   req.ResourceType,
		InstanceType:   req.InstanceType,
		OS:             req.OS,
		UnitPrice:      candidate.UnitPrice,
		Hours:          req.Hours,
		Quantity:       req.Quantity,
		CostPerUnit:    round(costPerUnit, 6),
		TotalCost:      round(totalCost, 6),
		Currency:       candidate.Currency,
		EffectiveDate:  candidate.EffectiveDate.Format(time.RFC3339),
		SelectionLogic: "latest_effective_date",
	})
}

// HandleBatch godoc
// @Summary Resolve costs for multiple cloud resources
// @Description Resolves costs for a list of resources in a single request.
// @Tags cost
// @Accept json
// @Produce json
// @Param request body BatchResolveRequest true "List of cost resolution parameters"
// @Success 200 {object} BatchResolveResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /cost/resolve/batch [post]
func (h *ResolveCostHandler) HandleBatch(c *gin.Context) {
	ctx := context.Background()

	var req BatchResolveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Error:   "invalid_request",
			Message: fmt.Sprintf("Invalid request body: %v", err),
		})
		return
	}

	results := make([]ResolveCostResponse, 0, len(req.Requests))
	errors := make([]BatchError, 0)

	// Create selector with database store (reused for all lookups in batch)
	store := database.NewPriceCandidateStore(h.repo)
	selector := pricing.NewSelector(store)

	for i, r := range req.Requests {
		key := pricing.CanonicalKey{
			Provider:     r.Provider,
			Region:       r.Region,
			Service:      r.Service,
			ResourceType: r.ResourceType,
			InstanceType: r.InstanceType,
			BillingModel: r.BillingModel,
			OS:           r.OS,
		}

		candidate, err := selector.Select(ctx, key)
		if err != nil {
			errors = append(errors, BatchError{
				Index:   i,
				Error:   "internal_error",
				Message: fmt.Sprintf("Error looking up price candidate: %v", err),
			})
			continue
		}

		if candidate == nil {
			errors = append(errors, BatchError{
				Index:   i,
				Error:   "price_not_found",
				Message: fmt.Sprintf("No eligible price candidate found for %s", key.String()),
			})
			continue
		}

		// Compute total cost
		costPerUnit := candidate.UnitPrice * r.Hours
		totalCost := costPerUnit * float64(r.Quantity)

		results = append(results, ResolveCostResponse{
			Provider:       r.Provider,
			Region:         r.Region,
			Service:        r.Service,
			ResourceType:   r.ResourceType,
			InstanceType:   r.InstanceType,
			OS:             r.OS,
			UnitPrice:      candidate.UnitPrice,
			Hours:          r.Hours,
			Quantity:       r.Quantity,
			CostPerUnit:    round(costPerUnit, 6),
			TotalCost:      round(totalCost, 6),
			Currency:       candidate.Currency,
			EffectiveDate:  candidate.EffectiveDate.Format(time.RFC3339),
			SelectionLogic: "latest_effective_date",
		})
	}

	c.JSON(http.StatusOK, BatchResolveResponse{
		Results: results,
		Errors:  errors,
	})
}

func round(val float64, precision int) float64 {
	multiplier := 1.0
	for i := 0; i < precision; i++ {
		multiplier *= 10
	}
	return float64(int(val*multiplier+0.5)) / multiplier
}
