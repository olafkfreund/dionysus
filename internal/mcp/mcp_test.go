package mcp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloud-slides/internal/db"
)

func setupTestMCPServer(t *testing.T) (*Server, *db.Client, string) {
	tmpDir, err := os.MkdirTemp("", "mcp-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}

	dbPath := filepath.Join(tmpDir, "test.db")
	client, err := db.NewClient(dbPath)
	if err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("failed to create db client: %v", err)
	}

	mcpServer := NewServer(client)
	return mcpServer, client, tmpDir
}

func TestMCPInitializeAndToolsList(t *testing.T) {
	mcpServer, client, tmpDir := setupTestMCPServer(t)
	defer os.RemoveAll(tmpDir)
	defer client.Close()

	apiKey := client.GetSetting("mcp_api_key", "")

	// 1. Test MCP Initialize
	initPayload := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(initPayload))
	req.Header.Set("Authorization", "Bearer "+apiKey)
	w := httptest.NewRecorder()

	mcpServer.HandleHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200 from /mcp initialize, got %d", w.Code)
	}

	var resp JSONRPCResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed unmarshaling initialize response: %v", err)
	}
	if resp.Error != nil {
		t.Fatalf("unexpected RPC error: %v", resp.Error)
	}

	// 2. Test Tools List
	listPayload := `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
	reqList := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(listPayload))
	reqList.Header.Set("Authorization", "Bearer "+apiKey)
	wList := httptest.NewRecorder()

	mcpServer.HandleHTTP(wList, reqList)
	if wList.Code != http.StatusOK {
		t.Fatalf("expected status 200 from /mcp tools/list, got %d", wList.Code)
	}
}

func TestMCPToolExecution(t *testing.T) {
	mcpServer, client, tmpDir := setupTestMCPServer(t)
	defer os.RemoveAll(tmpDir)
	defer client.Close()

	apiKey := client.GetSetting("mcp_api_key", "")

	// 1. Create presentation via MCP tool call
	createCall := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"create_presentation","arguments":{"title":"MCP Slide Deck","content":"# Hello MCP\n---\n## Slide 2"}}}`
	reqCreate := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(createCall))
	reqCreate.Header.Set("Authorization", "Bearer "+apiKey)
	wCreate := httptest.NewRecorder()

	mcpServer.HandleHTTP(wCreate, reqCreate)
	if wCreate.Code != http.StatusOK {
		t.Fatalf("expected status 200 from /mcp tools/call create_presentation, got %d", wCreate.Code)
	}

	// 2. List presentations via MCP tool call
	listCall := `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_presentations","arguments":{}}}`
	reqList := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(listCall))
	reqList.Header.Set("Authorization", "Bearer "+apiKey)
	wList := httptest.NewRecorder()

	mcpServer.HandleHTTP(wList, reqList)
	if wList.Code != http.StatusOK {
		t.Fatalf("expected status 200 from /mcp tools/call list_presentations, got %d", wList.Code)
	}

	// 3. Present slide via MCP tool call
	presentCall := `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"present_slide","arguments":{"id":"180c7ef3-61ac-4117-9139-92925b0d9a28","slide_index":0}}}`
	reqPresent := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(presentCall))
	reqPresent.Header.Set("Authorization", "Bearer "+apiKey)
	wPresent := httptest.NewRecorder()

	mcpServer.HandleHTTP(wPresent, reqPresent)
	if wPresent.Code != http.StatusOK {
		t.Fatalf("expected status 200 from /mcp tools/call present_slide, got %d", wPresent.Code)
	}

	// 4. Download presentation via MCP tool call
	downloadCall := `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"download_presentation","arguments":{"id":"180c7ef3-61ac-4117-9139-92925b0d9a28"}}}`
	reqDownload := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(downloadCall))
	reqDownload.Header.Set("Authorization", "Bearer "+apiKey)
	wDownload := httptest.NewRecorder()

	mcpServer.HandleHTTP(wDownload, reqDownload)
	if wDownload.Code != http.StatusOK {
		t.Fatalf("expected status 200 from /mcp tools/call download_presentation, got %d", wDownload.Code)
	}
}
