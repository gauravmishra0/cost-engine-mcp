package handlers

import (
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/cost-engine/cost-engine/internal/database"
	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/gin-gonic/gin"
)

// SyncAllHandler syncs pricing data for all 3 cloud providers in parallel.
type SyncAllHandler struct {
	aws   *AWSSyncHandler
	azure *AzureSyncHandler
	gcp   *GCPSyncHandler
}

// NewSyncAllHandler creates a new sync-all handler.
func NewSyncAllHandler(repo *database.Repository, log *logger.Logger) *SyncAllHandler {
	return &SyncAllHandler{
		aws:   NewAWSSyncHandler(repo, log),
		azure: NewAzureSyncHandler(repo, log),
		gcp:   NewGCPSyncHandler(repo, log),
	}
}

// SyncAllRequest allows per-cloud region overrides.
// Any omitted or empty field triggers auto-discovery for that cloud.
type SyncAllRequest struct {
	AWSRegions   []string `json:"aws_regions"   example:"[\"us-east-1\"]"   swaggertype:"array,string"`
	AzureRegions []string `json:"azure_regions" example:"[\"eastus\"]"       swaggertype:"array,string"`
	GCPRegions   []string `json:"gcp_regions"   example:"[\"us-central1\"]" swaggertype:"array,string"`
}

// SyncAllResult holds the per-cloud outcome.
type SyncAllResult struct {
	AWS   string `json:"aws"`
	Azure string `json:"azure"`
	GCP   string `json:"gcp"`
}

// Handle godoc
// @Summary Sync all clouds
// @Description Syncs pricing data for AWS, Azure, and GCP in parallel.
// @Description Each cloud syncs independently — one failure does not block the others.
// @Description Per-cloud regions are optional; omit for auto-discovery.
// @Tags sync
// @Accept json
// @Produce json
// @Param body body SyncAllRequest false "Per-cloud region overrides (all optional)"
// @Success 200 {object} SyncAllResult
// @Failure 207 {object} SyncAllResult "Partial success — at least one cloud failed"
// @Router /sync/all [post]
func (h *SyncAllHandler) Handle(c *gin.Context) {
	var req SyncAllRequest
	// Body is fully optional
	_ = c.ShouldBindJSON(&req)

	ctx := context.Background()

	type cloudResult struct {
		name string
		err  error
	}

	results := make(chan cloudResult, 3)
	var wg sync.WaitGroup

	// AWS
	wg.Add(1)
	go func() {
		defer wg.Done()
		err := h.aws.SyncProgrammatic(ctx, req.AWSRegions, nil)
		results <- cloudResult{"aws", err}
	}()

	// Azure
	wg.Add(1)
	go func() {
		defer wg.Done()
		err := h.azure.SyncProgrammatic(ctx, req.AzureRegions)
		results <- cloudResult{"azure", err}
	}()

	// GCP
	wg.Add(1)
	go func() {
		defer wg.Done()
		err := h.gcp.SyncProgrammatic(ctx, req.GCPRegions, nil)
		results <- cloudResult{"gcp", err}
	}()

	wg.Wait()
	close(results)

	resp := SyncAllResult{}
	anyFailed := false

	for r := range results {
		status := "ok"
		if r.err != nil {
			status = fmt.Sprintf("error: %v", r.err)
			anyFailed = true
		}
		switch r.name {
		case "aws":
			resp.AWS = status
		case "azure":
			resp.Azure = status
		case "gcp":
			resp.GCP = status
		}
	}

	statusCode := http.StatusOK
	if anyFailed {
		statusCode = http.StatusMultiStatus // 207 — partial success
	}

	c.JSON(statusCode, resp)
}
