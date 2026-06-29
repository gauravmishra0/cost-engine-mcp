package tracing

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
)

// ContextKey is used for storing values in context
type ContextKey string

const RequestIDKey ContextKey = "request_id"

// GenerateRequestID creates a new random request ID (16 bytes = 32 hex chars)
func GenerateRequestID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "unknown"
	}
	return hex.EncodeToString(b)
}

// WithRequestID adds a request ID to the context
func WithRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, RequestIDKey, requestID)
}

// FromContext retrieves the request ID from context
func FromContext(ctx context.Context) string {
	id, ok := ctx.Value(RequestIDKey).(string)
	if !ok {
		return "unknown"
	}
	return id
}

// AddToLogger adds request_id to a slog logger context
func AddToLogger(ctx context.Context, attrs ...slog.Attr) []slog.Attr {
	requestID := FromContext(ctx)
	return append([]slog.Attr{slog.String("request_id", requestID)}, attrs...)
}
