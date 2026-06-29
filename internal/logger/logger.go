package logger

import (
	"context"
	"log/slog"
	"os"
)

const (
	LevelDebug = "debug"
	LevelInfo  = "info"
	LevelWarn  = "warn"
	LevelError = "error"
)

// Logger is a wrapper around slog.Logger.
type Logger struct {
	*slog.Logger
}

// New creates a new structured JSON logger.
func New(level string) *Logger {
	var logLevel slog.Level
	switch level {
	case LevelDebug:
		logLevel = slog.LevelDebug
	case LevelWarn:
		logLevel = slog.LevelWarn
	case LevelError:
		logLevel = slog.LevelError
	case LevelInfo:
		fallthrough
	default:
		logLevel = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{
		Level: logLevel,
	}

	handler := slog.NewJSONHandler(os.Stdout, opts)
	return &Logger{slog.New(handler)}
}

// WithContext returns the logger (context is passed via method parameters).
func (l *Logger) WithContext(ctx context.Context) *Logger {
	_ = ctx // context is used in method calls, not stored
	return l
}

// WithRequestID adds a request ID to the logger.
func (l *Logger) WithRequestID(requestID string) *Logger {
	return &Logger{l.Logger.With(slog.String("request_id", requestID))}
}

// InfoRequest logs the start of a request.
func (l *Logger) InfoRequest(ctx context.Context, method, path string) {
	l.InfoContext(ctx, "request.start",
		slog.String("method", method),
		slog.String("path", path),
	)
}

// InfoRequestComplete logs the completion of a request.
func (l *Logger) InfoRequestComplete(ctx context.Context, method, path string, statusCode int, durationMs int64) {
	l.InfoContext(ctx, "request.complete",
		slog.String("method", method),
		slog.String("path", path),
		slog.Int("status_code", statusCode),
		slog.Int64("duration_ms", durationMs),
	)
}

// ErrorRequest logs a request error.
func (l *Logger) ErrorRequest(ctx context.Context, operation string, err error, attrs ...any) {
	args := []any{
		slog.String("operation", operation),
		slog.String("error", err.Error()),
	}
	args = append(args, attrs...)
	l.ErrorContext(ctx, "error", args...)
}

// ErrorContext logs an error with context.
func (l *Logger) ErrorContext(ctx context.Context, msg string, attrs ...any) {
	l.Logger.ErrorContext(ctx, msg, attrs...)
}

// InfoContext logs info with context.
func (l *Logger) InfoContext(ctx context.Context, msg string, attrs ...any) {
	l.Logger.InfoContext(ctx, msg, attrs...)
}

// WarnContext logs a warning with context.
func (l *Logger) WarnContext(ctx context.Context, msg string, attrs ...any) {
	l.Logger.WarnContext(ctx, msg, attrs...)
}

// DebugContext logs debug info with context.
func (l *Logger) DebugContext(ctx context.Context, msg string, attrs ...any) {
	l.Logger.DebugContext(ctx, msg, attrs...)
}
