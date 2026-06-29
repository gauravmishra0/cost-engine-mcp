// Package main implements a Model Context Protocol (MCP) server for the Cost Engine.
// This server exposes pricing data and cost resolution capabilities to AI assistants
// like Claude Desktop via the standardized MCP protocol.
//
// MCP Protocol:
//   - JSON-RPC 2.0 over stdio (standard input/output)
//   - Enables AI assistants to query cloud pricing data
//   - Supports tool calling for cost calculations
//   - Runs as a subprocess, communicates via newline-delimited JSON
//
// Available Tools:
//
//  1. resolve_cost - Calculate unit price and total cost for cloud resources
//     Supports: Azure VMs, AWS EC2, GCP Compute, databases, storage
//     Parameters: provider, region, service, resource_type, instance_type, etc.
//
//  2. get_health - Check API health and latest pricing data version
//     Returns: Database status, last sync timestamp, record counts
//
// Usage:
//
//	The server is typically invoked by an MCP client (e.g., Claude Desktop)
//	via Docker or direct execution:
//	  docker run --rm -i gauravmishra0/cost-engine:stable-mcp
//	  or: ./bin/mcp
//
// Environment Variables:
//
//	API_URL - Cost Engine API endpoint (default: http://localhost:9090)
//
// Communication Flow:
//  1. Client sends JSON-RPC request on stdin (initialize, list_tools, call_tool)
//  2. Server processes request and calls Cost Engine API
//  3. Server sends JSON-RPC response on stdout
//  4. Logs are written to stderr for debugging
//
// Architecture:
//   - Thin wrapper around Cost Engine HTTP API
//   - Stateless request/response model
//   - No persistent connections or state management
//   - Forwards requests to API and formats responses for MCP protocol
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"

	"github.com/cost-engine/cost-engine/internal/api/handlers"
	"github.com/cost-engine/cost-engine/pkg/mcp"
)

// JSONRPCRequest represents a standard MCP/JSON-RPC 2.0 request message.
// The MCP protocol uses JSON-RPC 2.0 as its transport layer.
//
// Fields:
//
//	JSONRPC - Protocol version, always "2.0"
//	ID - Unique request identifier (string, number, or null)
//	Method - RPC method name (e.g., "initialize", "list_tools", "call_tool")
//	Params - JSON-encoded parameters specific to the method
type JSONRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// JSONRPCResponse represents a standard MCP/JSON-RPC 2.0 response message.
// Each request must receive exactly one response with a matching ID.
//
// Fields:
//
//	JSONRPC - Protocol version, always "2.0"
//	ID - Matches the request ID that triggered this response
//	Result - Successful response data (mutually exclusive with Error)
//	Error - Error information if the request failed
type JSONRPCResponse struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id"`
	Result  any    `json:"result,omitempty"`
	Error   *Error `json:"error,omitempty"`
}

// Error represents a JSON-RPC 2.0 error object.
//
// Standard error codes:
//
//	-32700: Parse error (invalid JSON)
//	-32600: Invalid request (missing required fields)
//	-32601: Method not found
//	-32602: Invalid params
//	-32603: Internal error
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// main runs the MCP server's stdio communication loop.
//
// The server operates in a simple read-process-respond loop:
//  1. Read newline-delimited JSON from stdin
//  2. Parse as JSON-RPC 2.0 request
//  3. Route to appropriate handler method
//  4. Send JSON-RPC 2.0 response on stdout
//  5. Log debug information to stderr
//
// The loop continues until stdin is closed (EOF), which typically happens when:
//   - The parent process terminates
//   - The MCP client disconnects
//   - A pipe is broken
//
// All logs go to stderr to avoid interfering with JSON-RPC protocol on stdout.
func main() {
	log.Println("MCP server started: beginning main loop")
	// Enable logging to stderr for debugging.
	// Stdout is reserved for JSON-RPC protocol messages.
	log.SetOutput(os.Stderr)

	// Load API URL from environment or use default for local development.
	// In Docker, this should point to the pricing-api container.
	apiURL := os.Getenv("API_URL")
	if apiURL == "" {
		apiURL = "http://localhost:9090"
	}

	mcpServer := mcp.NewMCPServer(apiURL)
	reader := bufio.NewReader(os.Stdin)

	// MCP servers communicate over stdio using newline-delimited JSON.
	// Each line on stdin is a separate JSON-RPC request.
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if err == io.EOF {
				break
			}
			log.Printf("Error reading from stdin: %v", err)
			continue
		}

		var req JSONRPCRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			log.Printf("Failed to parse JSON-RPC request: %v", err)
			sendError(req.ID, -32700, "Parse error")
			continue
		}

		log.Printf("Received request: method=%s id=%v", req.Method, req.ID)
		handleRequest(req, mcpServer)
	}
}

// handleRequest routes JSON-RPC requests to appropriate handlers based on method name.
//
// Supported MCP methods:
//
//	initialize - Handshake to establish protocol version and capabilities
//	list_tools/tools/list - Return available tool definitions
//	call_tool/tools/call - Execute a specific tool with arguments
//	notifications/initialized - Acknowledgment after successful initialization
//	notifications/cancelled - Notification that a request was cancelled
//
// Unknown methods are silently ignored for forward compatibility with MCP protocol updates.
func handleRequest(req JSONRPCRequest, s *mcp.MCPServer) {
	log.Printf("Handling request: method=%s id=%v", req.Method, req.ID)
	switch req.Method {
	// Initialize handshake - first message from MCP client
	case "initialize":
		sendResult(req.ID, map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{},
			"serverInfo": map[string]string{
				"name":    "cost-engine",
				"version": "1.0.0",
			},
		})

	case "list_tools", "tools/list":
		sendResult(req.ID, map[string]any{
			"tools": []map[string]any{
				{
					"name":        "resolve_cost",
					"description": "Resolve the unit price and total cost for a cloud resource (Azure VM, SQL DB, AWS EC2, GCP Compute, etc.) in a specific region.",
					"inputSchema": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"provider": map[string]any{
								"type":        "string",
								"enum":        []string{"aws", "azure", "gcp"},
								"description": "Cloud provider identifier",
							},
							"region": map[string]any{
								"type":        "string",
								"description": "Cloud region code (e.g., us-east-1 for AWS, eastus2 for Azure, us-central1 for GCP)",
							},
							"service": map[string]any{
								"type":        "string",
								"enum":        []string{"compute", "database", "serverless", "storage", "cache", "other"},
								"description": "Service category",
							},
							"resource_type": map[string]any{
								"type":        "string",
								"description": "Resource type within the service (e.g., vm, db-instance, lambda, nosql)",
							},
							"instance_type": map[string]any{
								"type":        "string",
								"description": "Specific SKU or instance type (e.g., t3.medium for AWS, Standard_D2s_v3 for Azure, n1-standard-2 for GCP)",
							},
							"billing_model": map[string]any{
								"type":        "string",
								"enum":        []string{"hourly", "usage-based"},
								"description": "Pricing model",
							},
							"os": map[string]any{
								"type":        "string",
								"default":     "linux",
								"description": "Operating system. Defaults to linux if omitted.",
							},
							"quantity": map[string]any{
								"type":        "integer",
								"default":     1,
								"description": "Number of instances/units. Defaults to 1 if omitted.",
							},
							"hours": map[string]any{
								"type":        "number",
								"default":     730,
								"description": "Usage hours for cost calculation. 730 = full month. Defaults to 730 if omitted.",
							},
						},
						"required": []string{"provider", "region", "service", "resource_type", "instance_type", "billing_model"},
					},
				},
				{
					"name":        "get_health",
					"description": "Get the current health status of the pricing engine and the latest pricing data version.",
				},
			},
		})

	case "call_tool", "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			sendError(req.ID, -32602, "Invalid params")
			return
		}

		switch params.Name {
		case "resolve_cost":
			var args handlers.ResolveCostRequest
			if err := json.Unmarshal(params.Arguments, &args); err != nil {
				sendToolError(req.ID, fmt.Sprintf("Invalid arguments: %v", err))
				return
			}
			// Defaults
			if args.OS == "" {
				args.OS = "linux"
			}
			if args.Quantity == 0 {
				args.Quantity = 1
			}
			if args.Hours == 0 {
				args.Hours = 730
			}

			resp, err := s.ResolveCost(args)
			if err != nil {
				sendToolError(req.ID, err.Error())
				return
			}
			sendToolResult(req.ID, resp)

		case "get_health":
			resp, err := s.GetHealth()
			if err != nil {
				sendToolError(req.ID, err.Error())
				return
			}
			sendToolResult(req.ID, resp)

		default:
			sendError(req.ID, -32601, "Tool not found")
		}

	case "notifications/initialized", "notifications/cancelled":
		// Acknowledge notifications without response
		return

	default:
		// Silently ignore other methods for minimal implementation
	}
}

// sendResult sends a successful JSON-RPC response with the given result data.
// The response ID matches the request ID for client correlation.
func sendResult(id any, result any) {
	resp := JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	}
	log.Printf("Sending result for id=%v: %v", id, result)
	send(resp)
}

// sendToolResult wraps a tool execution result in MCP's expected content format.
// MCP protocol requires tool results to be wrapped in a content array with type annotations.
func sendToolResult(id any, result any) {
	sendResult(id, map[string]any{
		"content": []map[string]any{
			{
				"type": "text",
				"text": toJSON(result),
			},
		},
	})
}

// sendToolError sends a tool execution error in MCP's expected format.
// Errors are returned as successful JSON-RPC responses with isError=true,
// allowing the client to distinguish tool failures from protocol errors.
func sendToolError(id any, message string) {
	sendResult(id, map[string]any{
		"isError": true,
		"content": []map[string]any{
			{
				"type": "text",
				"text": message,
			},
		},
	})
}

// sendError sends a JSON-RPC error response for protocol-level failures.
// Used for parse errors, invalid requests, method not found, etc.
// Standard JSON-RPC 2.0 error codes should be used.
func sendError(id any, code int, message string) {
	resp := JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error: &Error{
			Code:    code,
			Message: message,
		},
	}
	log.Printf("Sending error for id=%v: code=%d message=%s", id, code, message)
	send(resp)
}

// send marshals and writes a JSON-RPC message to stdout followed by a newline.
// The newline delimiter is required by MCP protocol for message framing.
func send(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

// toJSON converts a value to pretty-printed JSON for human-readable tool results.
// Used when returning tool execution results to the MCP client.
func toJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}
