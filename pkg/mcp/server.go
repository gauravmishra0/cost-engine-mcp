package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/cost-engine/cost-engine/internal/api/handlers"
)

// MCPServer is a read-only Model Context Protocol server.
// It provides tools for LLMs to query pricing information.
// All operations are stateless and delegate to the Pricing Service API.
type MCPServer struct {
	apiURL     string // Base URL of the Pricing Service (e.g., "http://localhost:8080")
	httpClient *http.Client
}

// NewMCPServer creates a new MCP server.
func NewMCPServer(apiURL string) *MCPServer {
	return &MCPServer{
		apiURL: apiURL,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

// ResolveCost calls the pricing service to resolve cost for a specific resource.
// Tool name: resolve_cost
func (s *MCPServer) ResolveCost(req handlers.ResolveCostRequest) (*handlers.ResolveCostResponse, error) {
	return s.callResolveAPI("/v1/cost/resolve", req)
}

// GetHealth returns current API health and latest pricing version information.
// Tool name: get_health
func (s *MCPServer) GetHealth() (*handlers.HealthResponse, error) {
	url := fmt.Sprintf("%s/v1/health", s.apiURL)
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to call health API: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("health API returned %d: %s", resp.StatusCode, string(body))
	}

	var health handlers.HealthResponse
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &health, nil
}

// callResolveAPI is a helper to make calls to the pricing resolve API.
func (s *MCPServer) callResolveAPI(endpoint string, body handlers.ResolveCostRequest) (*handlers.ResolveCostResponse, error) {
	url := fmt.Sprintf("%s%s", s.apiURL, endpoint)

	bodyBytes, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request body: %w", err)
	}

	req, err := http.NewRequest("POST", url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to call pricing API: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("pricing API returned %d: %s", resp.StatusCode, string(respBody))
	}

	var response handlers.ResolveCostResponse
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &response, nil
}
