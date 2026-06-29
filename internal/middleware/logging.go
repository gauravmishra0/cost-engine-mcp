package middleware

import (
	"context"
	"fmt"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/cost-engine/cost-engine/internal/logger"
)

// LoggingMiddleware logs all HTTP requests and responses.
func LoggingMiddleware(log *logger.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		// Generate request ID
		requestID := c.GetHeader("X-Request-ID")
		if requestID == "" {
			requestID = uuid.New().String()
		}

		// Inject logger with request ID into context
		ctx := c.Request.Context()
		logWithID := log.WithRequestID(requestID)
		c.Request = c.Request.WithContext(context.WithValue(ctx, "logger", logWithID))

		// Log request start
		logWithID.InfoRequest(ctx, c.Request.Method, c.Request.URL.Path)

		// Track timing
		startTime := time.Now()

		// Process request
		c.Next()

		// Log request completion
		duration := time.Since(startTime).Milliseconds()
		logWithID.InfoRequestComplete(ctx, c.Request.Method, c.Request.URL.Path, c.Writer.Status(), duration)
	}
}

// RecoveryMiddleware recovers from panics and logs them.
func RecoveryMiddleware(log *logger.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if err := recover(); err != nil {
				ctx := c.Request.Context()
				logWithID := getLoggerFromContext(ctx, log)
				logWithID.ErrorRequest(ctx, "panic", fmt.Errorf("panic: %v", err))

				c.JSON(500, gin.H{
					"error": "internal_server_error",
					"message": "an unexpected error occurred",
				})
			}
		}()
		c.Next()
	}
}

// getLoggerFromContext retrieves the logger from context or returns the default.
func getLoggerFromContext(ctx context.Context, defaultLog *logger.Logger) *logger.Logger {
	if log, ok := ctx.Value("logger").(*logger.Logger); ok {
		return log
	}
	return defaultLog
}
