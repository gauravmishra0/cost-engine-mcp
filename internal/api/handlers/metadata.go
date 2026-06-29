package handlers

import (
	"net/http"

	"github.com/cost-engine/cost-engine/internal/database"
	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/gin-gonic/gin"
)

type MetadataHandler struct {
	repo *database.Repository
	log  *logger.Logger
}

func NewMetadataHandler(repo *database.Repository, log *logger.Logger) *MetadataHandler {
	return &MetadataHandler{repo: repo, log: log}
}

// GetRegions godoc
// @Summary List available regions
// @Description Returns available regions for a specific cloud provider.
// @Tags metadata
// @Produce json
// @Param provider query string true "Cloud provider (aws, azure, gcp)"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} map[string]interface{}
// @Router /metadata/regions [get]
func (h *MetadataHandler) GetRegions(c *gin.Context) {
	provider := c.Query("provider")
	if provider == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "provider is required"})
		return
	}

	regions, err := h.repo.GetDistinctRegions(c.Request.Context(), provider)
	if err != nil {
		h.log.Error("Failed to fetch regions", "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch regions"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"provider": provider,
		"regions":  regions,
		"count":    len(regions),
	})
}

// GetServices godoc
// @Summary List available services
// @Description Returns available services for a specific cloud provider and optional region.
// @Tags metadata
// @Produce json
// @Param provider query string true "Cloud provider (aws, azure, gcp)"
// @Param region query string false "Optional cloud region"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} map[string]interface{}
// @Router /metadata/services [get]
func (h *MetadataHandler) GetServices(c *gin.Context) {
	provider := c.Query("provider")
	if provider == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "provider is required"})
		return
	}
	region := c.Query("region") // optional

	services, err := h.repo.GetDistinctServices(c.Request.Context(), provider, region)
	if err != nil {
		h.log.Error("Failed to fetch services", "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch services"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"provider": provider,
		"region":   region,
		"services": services,
		"count":    len(services),
	})
}

// GetResourceTypes godoc
// @Summary List available resource types
// @Description Returns available resource types for a specific provider and service.
// @Tags metadata
// @Produce json
// @Param provider query string true "Cloud provider (aws, azure, gcp)"
// @Param service query string true "Service name (compute, cloudsql, etc.)"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} map[string]interface{}
// @Router /metadata/resources [get]
func (h *MetadataHandler) GetResourceTypes(c *gin.Context) {
	provider := c.Query("provider")
	service := c.Query("service")
	if provider == "" || service == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "provider and service are required"})
		return
	}

	types, err := h.repo.GetDistinctResourceTypes(c.Request.Context(), provider, service)
	if err != nil {
		h.log.Error("Failed to fetch resource types", "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch resource types"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"provider":       provider,
		"service":        service,
		"resource_types": types,
		"count":          len(types),
	})
}
