package mcp

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/cloud-slides/internal/db"
)

// Server implements Model Context Protocol (MCP) JSON-RPC 2.0 interface
type Server struct {
	db *db.Client
}

// NewServer creates a new MCP Server instance
func NewServer(dbClient *db.Client) *Server {
	return &Server{db: dbClient}
}

// JSON-RPC 2.0 Request Structure
type JSONRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      interface{}     `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// JSON-RPC 2.0 Response Structure
type JSONRPCResponse struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      interface{} `json:"id,omitempty"`
	Result  interface{} `json:"result,omitempty"`
	Error   *RPCError   `json:"error,omitempty"`
}

type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type ToolCallParams struct {
	Name      string                 `json:"name"`
	Arguments map[string]interface{} `json:"arguments"`
}

// HandleHTTP processes incoming MCP HTTP JSON-RPC 2.0 requests
func (s *Server) HandleHTTP(w http.ResponseWriter, r *http.Request) {
	// Enable CORS for web/AI clients
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Key")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}

	// 1. Verify Access / API Key
	mcpEnabled := s.db.GetSetting("mcp_enabled", "true") == "true"
	if !mcpEnabled {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(JSONRPCResponse{
			JSONRPC: "2.0",
			Error:   &RPCError{Code: -32000, Message: "MCP Server is currently disabled in Dionysus settings"},
		})
		return
	}

	configuredKey := s.db.GetSetting("mcp_api_key", "")
	if configuredKey != "" {
		reqKey := r.Header.Get("X-API-Key")
		if reqKey == "" {
			authHeader := r.Header.Get("Authorization")
			if strings.HasPrefix(authHeader, "Bearer ") {
				reqKey = strings.TrimPrefix(authHeader, "Bearer ")
			}
		}
		if reqKey == "" {
			reqKey = r.URL.Query().Get("api_key")
		}

		if reqKey != configuredKey {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(JSONRPCResponse{
				JSONRPC: "2.0",
				Error:   &RPCError{Code: -32001, Message: "Invalid or missing MCP API Key"},
			})
			return
		}
	}

	if r.Method == http.MethodGet {
		// Return MCP server health and info
		defs := s.getToolDefinitions()
		toolNames := make([]string, len(defs))
		for i, d := range defs {
			toolNames[i], _ = d["name"].(string)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"name":    "Dionysus MCP Server",
			"version": "1.0.0",
			"tools":   toolNames,
		})
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}

	var req JSONRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(JSONRPCResponse{
			JSONRPC: "2.0",
			Error:   &RPCError{Code: -32700, Message: "Parse error"},
		})
		return
	}

	resp := s.ProcessRequest(req)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// ProcessRequest routes JSON-RPC method calls
func (s *Server) ProcessRequest(req JSONRPCRequest) JSONRPCResponse {
	switch req.Method {
	case "initialize":
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]interface{}{
					"tools": map[string]interface{}{},
				},
				"serverInfo": map[string]interface{}{
					"name":    "Dionysus MCP Server",
					"version": "1.0.0",
				},
			},
		}

	case "notifications/initialized":
		return JSONRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]interface{}{}}

	case "tools/list":
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"tools": s.getToolDefinitions(),
			},
		}

	case "tools/call":
		var params ToolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &RPCError{Code: -32602, Message: "Invalid params"},
			}
		}

		resultText, err := s.executeTool(params.Name, params.Arguments)
		if err != nil {
			return JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &RPCError{Code: -32603, Message: err.Error()},
			}
		}

		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"content": []map[string]interface{}{
					{
						"type": "text",
						"text": resultText,
					},
				},
			},
		}

	default:
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: -32601, Message: fmt.Sprintf("Method not found: %s", req.Method)},
		}
	}
}

// Tools returns the MCP tool definitions (name/description/inputSchema), so other
// subsystems (e.g. the LLM proxy) can expose the same tools without duplicating them.
func (s *Server) Tools() []map[string]interface{} {
	return s.getToolDefinitions()
}

// CallTool executes a tool by name and returns its text result. Shared entry point
// for the MCP JSON-RPC handler and the in-process LLM tool-calling loop.
func (s *Server) CallTool(name string, args map[string]interface{}) (string, error) {
	return s.executeTool(name, args)
}

func (s *Server) getToolDefinitions() []map[string]interface{} {
	return []map[string]interface{}{
		{
			"name":        "list_presentations",
			"description": "List all slide presentations available in Dionysus",
			"inputSchema": map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{},
			},
		},
		{
			"name":        "get_presentation",
			"description": "Get presentation title and Markdown content by presentation ID",
			"inputSchema": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{
						"type":        "string",
						"description": "The unique ID of the presentation",
					},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "create_presentation",
			"description": "Create a new Markdown presentation deck in Dionysus",
			"inputSchema": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"title": map[string]interface{}{
						"type":        "string",
						"description": "Title of the presentation",
					},
					"content": map[string]interface{}{
						"type":        "string",
						"description": "Markdown slide content (use --- to separate slides)",
					},
				},
				"required": []string{"title", "content"},
			},
		},
		{
			"name":        "update_presentation",
			"description": "Update title or Markdown content of an existing presentation deck",
			"inputSchema": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{
						"type":        "string",
						"description": "The unique ID of the presentation to update",
					},
					"title": map[string]interface{}{
						"type":        "string",
						"description": "Updated title of the presentation",
					},
					"content": map[string]interface{}{
						"type":        "string",
						"description": "Updated Markdown content of the presentation",
					},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "delete_presentation",
			"description": "Delete a presentation deck by ID",
			"inputSchema": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{
						"type":        "string",
						"description": "The unique ID of the presentation to delete",
					},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "seed_multimedia_demo",
			"description": "Seed the rich multimedia demo presentation with Mermaid diagrams and video",
			"inputSchema": map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{},
			},
		},
		{
			"name":        "present_slide",
			"description": "Present or preview slides of a presentation deck. Returns web viewer URL, terminal SSH command, slide breakdown, and slide preview",
			"inputSchema": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{
						"type":        "string",
						"description": "The unique ID of the presentation to present",
					},
					"slide_index": map[string]interface{}{
						"type":        "integer",
						"description": "Optional 0-indexed slide index to present/preview",
					},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "download_presentation",
			"description": "Download presentation deck in raw Markdown or get direct raw download URL",
			"inputSchema": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{
						"type":        "string",
						"description": "The unique ID of the presentation to download",
					},
					"format": map[string]interface{}{
						"type":        "string",
						"description": "Format for download (default: 'markdown')",
					},
				},
				"required": []string{"id"},
			},
		},
	}
}

func (s *Server) executeTool(name string, args map[string]interface{}) (string, error) {
	// Find admin/default user to associate actions with if needed
	adminUser, _ := s.db.GetUserByEmail("admin@dionysus.local")
	userID := "admin-local-id"
	if adminUser != nil {
		userID = adminUser.ID
	}

	switch name {
	case "list_presentations":
		presentations, err := s.db.GetAllPresentations()
		if err != nil {
			return "", err
		}
		data, _ := json.MarshalIndent(presentations, "", "  ")
		return string(data), nil

	case "get_presentation":
		id, _ := args["id"].(string)
		if id == "" {
			return "", fmt.Errorf("missing presentation id parameter")
		}
		p, err := s.db.GetPresentation(id)
		if err != nil {
			return "", err
		}
		if p == nil {
			return "", fmt.Errorf("presentation not found: %s", id)
		}
		data, _ := json.MarshalIndent(p, "", "  ")
		return string(data), nil

	case "create_presentation":
		title, _ := args["title"].(string)
		content, _ := args["content"].(string)
		if title == "" || content == "" {
			return "", fmt.Errorf("title and content parameters are required")
		}
		p, err := s.db.CreatePresentation(userID, title, content, "mcp", nil, "")
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Successfully created presentation '%s' (ID: %s)", p.Title, p.ID), nil

	case "update_presentation":
		id, _ := args["id"].(string)
		if id == "" {
			return "", fmt.Errorf("missing presentation id parameter")
		}
		existing, err := s.db.GetPresentation(id)
		if err != nil || existing == nil {
			return "", fmt.Errorf("presentation not found: %s", id)
		}
		title := existing.Title
		content := existing.Content

		if t, ok := args["title"].(string); ok && t != "" {
			title = t
		}
		if c, ok := args["content"].(string); ok && c != "" {
			content = c
		}

		if err := s.db.UpdatePresentation(id, title, content); err != nil {
			return "", err
		}
		return fmt.Sprintf("Successfully updated presentation '%s' (ID: %s)", title, id), nil

	case "delete_presentation":
		id, _ := args["id"].(string)
		if id == "" {
			return "", fmt.Errorf("missing presentation id parameter")
		}
		if err := s.db.DeletePresentation(id); err != nil {
			return "", err
		}
		return fmt.Sprintf("Successfully deleted presentation %s", id), nil

	case "seed_multimedia_demo":
		p, err := s.db.SeedMultimediaDemo(userID)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Successfully seeded multimedia presentation demo '%s' (ID: %s)", p.Title, p.ID), nil

	case "present_slide":
		id, _ := args["id"].(string)
		if id == "" {
			return "", fmt.Errorf("missing presentation id parameter")
		}
		p, err := s.db.GetPresentation(id)
		if err != nil || p == nil {
			return "", fmt.Errorf("presentation not found: %s", id)
		}

		slides := strings.Split(p.Content, "---")
		slideIdx := 0
		if idxVal, ok := args["slide_index"].(float64); ok {
			slideIdx = int(idxVal)
		}
		if slideIdx < 0 {
			slideIdx = 0
		}
		if slideIdx >= len(slides) {
			slideIdx = len(slides) - 1
		}

		slidePreview := ""
		if len(slides) > 0 && slideIdx < len(slides) {
			slidePreview = strings.TrimSpace(slides[slideIdx])
		}

		res := map[string]interface{}{
			"id":                p.ID,
			"title":             p.Title,
			"total_slides":      len(slides),
			"current_slide":     slideIdx + 1,
			"slide_preview":     slidePreview,
			"web_presentation":  fmt.Sprintf("/p/%s#/%d", p.ID, slideIdx),
			"raw_markdown_url":  fmt.Sprintf("/p/raw/%s", p.ID),
			"terminal_present":  "ssh -p 2222 localhost",
		}
		data, _ := json.MarshalIndent(res, "", "  ")
		return string(data), nil

	case "download_presentation":
		id, _ := args["id"].(string)
		if id == "" {
			return "", fmt.Errorf("missing presentation id parameter")
		}
		p, err := s.db.GetPresentation(id)
		if err != nil || p == nil {
			return "", fmt.Errorf("presentation not found: %s", id)
		}

		res := map[string]interface{}{
			"id":               p.ID,
			"title":            p.Title,
			"filename":         fmt.Sprintf("%s.md", strings.ReplaceAll(p.Title, " ", "_")),
			"content_size":     len(p.Content),
			"raw_markdown_url": fmt.Sprintf("/p/raw/%s", p.ID),
			"content":          p.Content,
		}
		data, _ := json.MarshalIndent(res, "", "  ")
		return string(data), nil

	default:
		return "", fmt.Errorf("unknown tool: %s", name)
	}
}
