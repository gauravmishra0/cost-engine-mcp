package api

import (
	"github.com/cost-engine/cost-engine/internal/api/handlers"
	"github.com/cost-engine/cost-engine/internal/database"
	"github.com/cost-engine/cost-engine/internal/logger"
	"github.com/gin-gonic/gin"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

// NewRouter creates and configures the Gin router with all API endpoints.
func NewRouter(repo *database.Repository, log *logger.Logger) *gin.Engine {
	// Set Gin mode
	gin.SetMode(gin.ReleaseMode)

	router := gin.New()

	// Middleware
	router.Use(gin.Recovery())
	router.Use(LoggerMiddleware(log))
	router.Use(CORSMiddleware())

	// Swagger documentation
	router.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))

	// API v1 routes
	v1 := router.Group("/v1")
	{
		// Health check
		v1.GET("/health", handlers.NewHealthHandler(repo).Handle)

		// Sync endpoints — fetch & store pricing data from cloud provider APIs
		syncGroup := v1.Group("/sync")
		{
			syncGroup.POST("/aws",   handlers.NewAWSSyncHandler(repo, log).Handle)
			syncGroup.POST("/azure", handlers.NewAzureSyncHandler(repo, log).Handle)
			syncGroup.POST("/gcp",   handlers.NewGCPSyncHandler(repo, log).Handle)
			syncGroup.POST("/all",   handlers.NewSyncAllHandler(repo, log).Handle)
			syncGroup.GET("/status", handlers.NewStatusHandler(repo, log).GetSyncStatus)
		}

		// Metadata endpoints (New)
		metaGroup := v1.Group("/metadata")
		{
			metaHandler := handlers.NewMetadataHandler(repo, log)
			metaGroup.GET("/regions", metaHandler.GetRegions)
			metaGroup.GET("/services", metaHandler.GetServices)
			metaGroup.GET("/resources", metaHandler.GetResourceTypes)
		}

		// Cost resolution endpoint (Phase B)
		costGroup := v1.Group("/cost")
		{
			costHandler := handlers.NewResolveCostHandler(repo, log)
			costGroup.POST("/resolve", costHandler.Handle)
			costGroup.POST("/resolve/batch", costHandler.HandleBatch)

			// Direct resolution: accepts source_service (cloud-native name) + instance_type per node.
			// Used by the mpaas-ai service for architecture cost calculations.
			directHandler := handlers.NewDirectResolveHandler(repo, log)
			costGroup.POST("/resolve-direct", directHandler.Handle)
		}
	}

	return router
}

// LoggerMiddleware logs HTTP requests using structured logger.
func LoggerMiddleware(log *logger.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := c.Request.Context()

		// Process request
		c.Next()

		// Log after request
		log.InfoContext(start, "http.request",
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", c.Writer.Status(),
			"ip", c.ClientIP(),
		)
	}
}

// CORSMiddleware adds CORS headers.
func CORSMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Writer.Header().Set("Access-Control-Allow-Origin", "*")
		c.Writer.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		c.Writer.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")

		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}

		c.Next()
	}
}
