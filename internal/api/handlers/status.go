package handlers

import (
	"net/http"

	"github.com/cost-engine/cost-engine/internal/database"
	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/gin-gonic/gin"
)

type StatusHandler struct {
	repo *database.Repository
	log  *logger.Logger
}

func NewStatusHandler(repo *database.Repository, log *logger.Logger) *StatusHandler {
	return &StatusHandler{repo: repo, log: log}
}

// GetSyncStatus godoc
// @Summary Get sync status history
// @Description Returns the recent ingestion history including status, duration, and processed rows.
// @Tags sync
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Failure 500 {object} map[string]interface{}
// @Router /sync/status [get]
func (h *StatusHandler) GetSyncStatus(c *gin.Context) {
	versions, err := h.repo.GetPricingVersions(c.Request.Context(), 10) // Limit to last 10
	if err != nil {
		h.log.Error("Failed to fetch sync status", "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch status"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"pricing_versions": versions,
	})
}
