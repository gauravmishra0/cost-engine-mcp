package errors

import (
	"fmt"
	"net/http"
)

// AppError represents a typed application error.
type AppError struct {
	Code    string
	Message string
	Status  int
	Details map[string]any
}

// Error implements the error interface.
func (e *AppError) Error() string {
	return fmt.Sprintf("[%s] %s", e.Code, e.Message)
}

// NewAppError creates a new application error.
func NewAppError(code string, message string, status int) *AppError {
	return &AppError{
		Code:    code,
		Message: message,
		Status:  status,
		Details: make(map[string]any),
	}
}

// WithDetail adds a detail to the error.
func (e *AppError) WithDetail(key string, value any) *AppError {
	e.Details[key] = value
	return e
}

// Common errors

// ErrInvalidInput is returned when input validation fails.
func ErrInvalidInput(message string) *AppError {
	return NewAppError("INVALID_INPUT", message, http.StatusBadRequest)
}

// ErrMissingField is returned when a required field is missing.
func ErrMissingField(fieldName string) *AppError {
	return NewAppError("MISSING_FIELD", fmt.Sprintf("missing required field: %s", fieldName), http.StatusBadRequest)
}

// ErrInvalidRange is returned when a numeric value is outside allowed range.
func ErrInvalidRange(fieldName string, min, max any) *AppError {
	return NewAppError("INVALID_RANGE",
		fmt.Sprintf("%s must be between %v and %v", fieldName, min, max),
		http.StatusBadRequest).
		WithDetail("field", fieldName).
		WithDetail("min", min).
		WithDetail("max", max)
}

// ErrPriceNotFound is returned when a price lookup fails.
func ErrPriceNotFound(provider, region, sku string) *AppError {
	return NewAppError("PRICE_NOT_FOUND",
		fmt.Sprintf("no price found for %s:%s:%s", provider, region, sku),
		http.StatusNotFound).
		WithDetail("provider", provider).
		WithDetail("region", region).
		WithDetail("sku", sku)
}

// ErrPricingVersionMissing is returned when no pricing version is available.
func ErrPricingVersionMissing() *AppError {
	return NewAppError("PRICING_VERSION_MISSING",
		"no pricing data available; run ingestion first",
		http.StatusServiceUnavailable)
}

// ErrUnsupportedService is returned when a service is not supported.
func ErrUnsupportedService(service string) *AppError {
	return NewAppError("UNSUPPORTED_SERVICE",
		fmt.Sprintf("service '%s' is not supported in v1", service),
		http.StatusBadRequest).
		WithDetail("service", service)
}

// ErrUnsupportedRegion is returned when a region is not supported.
func ErrUnsupportedRegion(region string) *AppError {
	return NewAppError("UNSUPPORTED_REGION",
		fmt.Sprintf("region '%s' is not supported or not available", region),
		http.StatusBadRequest).
		WithDetail("region", region)
}

// ErrDatabaseError is returned for database errors.
func ErrDatabaseError(operation string, err error) *AppError {
	return NewAppError("DATABASE_ERROR",
		fmt.Sprintf("database operation '%s' failed", operation),
		http.StatusInternalServerError).
		WithDetail("operation", operation).
		WithDetail("error_type", fmt.Sprintf("%T", err))
}

// ErrInternalError is returned for unexpected internal errors.
func ErrInternalError(message string) *AppError {
	return NewAppError("INTERNAL_ERROR", message, http.StatusInternalServerError)
}

// IsAppError checks if an error is an AppError.
func IsAppError(err error) bool {
	_, ok := err.(*AppError)
	return ok
}

// AsAppError converts an error to AppError if possible.
func AsAppError(err error) *AppError {
	if appErr, ok := err.(*AppError); ok {
		return appErr
	}
	return ErrInternalError(err.Error())
}
