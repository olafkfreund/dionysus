package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestOpenAIToolLoop verifies the loop: first response asks to call a tool, the
// loop executes it via the caller, feeds the result back, and returns the final
// answer from the second response.
func TestOpenAIToolLoop(t *testing.T) {
	var called []string
	caller := func(name string, args map[string]interface{}) (string, error) {
		called = append(called, name)
		return `[{"id":"1","title":"Deck A"}]`, nil
	}

	turn := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify the tool schema is forwarded on the first turn.
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["tools"]; !ok {
			t.Error("tools not forwarded to provider")
		}
		w.Header().Set("Content-Type", "application/json")
		if turn == 0 {
			turn++
			// Ask the loop to call list_presentations.
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"tc1","type":"function","function":{"name":"list_presentations","arguments":"{}"}}]}}]}`))
			return
		}
		// Second turn: the tool result should now be in the messages.
		raw, _ := json.Marshal(body["messages"])
		if !strings.Contains(string(raw), "Deck A") {
			t.Errorf("tool result not fed back to provider; messages=%s", raw)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"You have 1 deck: Deck A."}}]}`))
	}))
	defer srv.Close()

	tools := mcpToolsToOpenAI([]map[string]interface{}{
		{"name": "list_presentations", "description": "list", "inputSchema": map[string]interface{}{"type": "object"}},
	})
	msgs := []oaMessage{{Role: "user", Content: "list my decks"}}

	reply, err := runOpenAIToolLoop(context.Background(), srv.URL, "k", "test-model", msgs, tools, caller)
	if err != nil {
		t.Fatalf("loop error: %v", err)
	}
	if reply != "You have 1 deck: Deck A." {
		t.Errorf("unexpected reply: %q", reply)
	}
	if len(called) != 1 || called[0] != "list_presentations" {
		t.Errorf("expected list_presentations called once, got %v", called)
	}
}
