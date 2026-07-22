package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// LLM chat proxy. The browser posts a conversation to /api/llm/chat; the server
// picks the configured provider, holds any API key, and runs the tool-calling loop
// against the MCP tools so the model can read/create/update/delete presentations.
//
// Providers:
//   - ollama / openai: both speak the OpenAI /v1/chat/completions API (Ollama
//     exposes it at <url>/v1), so one adapter (runOpenAIToolLoop) covers both.
//   - gemini: Google Generative Language API (runGeminiToolLoop).
//
// ponytail: capped at maxToolIters tool rounds; raise if a workflow needs deeper chains.
const maxToolIters = 6

type toolCaller func(name string, args map[string]interface{}) (string, error)

var llmHTTP = &http.Client{Timeout: 90 * time.Second}

func (s *Server) handleAPILLMChat(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		writeJSONErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		Provider string `json:"provider"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(req.Messages) == 0 {
		writeJSONErr(w, http.StatusBadRequest, "no messages")
		return
	}

	provider := req.Provider
	if provider == "" {
		provider = s.db.GetSetting("llm_provider", "ollama")
	}

	tools := s.mcpServer.Tools()
	call := s.mcpServer.CallTool
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()

	var reply string
	var err error
	switch provider {
	case "openai", "ollama":
		var base, key, model string
		if provider == "ollama" {
			base = strings.TrimRight(s.db.GetSetting("llm_ollama_url", "http://localhost:11434"), "/") + "/v1"
			key = "ollama" // Ollama ignores the key but the OpenAI client sends one
			model = s.db.GetSetting("llm_ollama_model", "llama3.1")
		} else {
			base = strings.TrimRight(s.db.GetSetting("llm_openai_base", "https://api.openai.com/v1"), "/")
			key = s.db.GetSetting("llm_openai_key", "")
			model = s.db.GetSetting("llm_openai_model", "gpt-4o-mini")
		}
		msgs := make([]oaMessage, len(req.Messages))
		for i, m := range req.Messages {
			msgs[i] = oaMessage{Role: m.Role, Content: m.Content}
		}
		reply, err = runOpenAIToolLoop(ctx, base, key, model, msgs, mcpToolsToOpenAI(tools), call)
	case "gemini":
		key := s.db.GetSetting("llm_gemini_key", "")
		model := s.db.GetSetting("llm_gemini_model", "gemini-2.0-flash")
		if key == "" {
			writeJSONErr(w, http.StatusBadRequest, "Gemini API key is not set in Settings")
			return
		}
		var contents []gemContent
		for _, m := range req.Messages {
			role := "user"
			if m.Role == "assistant" {
				role = "model"
			}
			contents = append(contents, gemContent{Role: role, Parts: []gemPart{{Text: m.Content}}})
		}
		reply, err = runGeminiToolLoop(ctx, key, model, contents, mcpToolsToGemini(tools), call)
	default:
		writeJSONErr(w, http.StatusBadRequest, "unknown provider: "+provider)
		return
	}

	if err != nil {
		writeJSONErr(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"reply": reply})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func writeJSONErr(w http.ResponseWriter, code int, msg string) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// --- OpenAI-compatible (OpenAI + Ollama) ---

type oaMessage struct {
	Role       string       `json:"role"`
	Content    string       `json:"content,omitempty"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
}

type oaToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function oaFunc `json:"function"`
}

type oaFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // JSON-encoded object
}

type oaTool struct {
	Type     string                 `json:"type"`
	Function map[string]interface{} `json:"function"`
}

func mcpToolsToOpenAI(tools []map[string]interface{}) []oaTool {
	out := make([]oaTool, 0, len(tools))
	for _, t := range tools {
		out = append(out, oaTool{
			Type: "function",
			Function: map[string]interface{}{
				"name":        t["name"],
				"description": t["description"],
				"parameters":  t["inputSchema"],
			},
		})
	}
	return out
}

func runOpenAIToolLoop(ctx context.Context, base, key, model string, msgs []oaMessage, tools []oaTool, call toolCaller) (string, error) {
	for iter := 0; iter < maxToolIters; iter++ {
		body := map[string]interface{}{"model": model, "messages": msgs, "tools": tools}
		var resp struct {
			Choices []struct {
				Message oaMessage `json:"message"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := postJSON(ctx, base+"/chat/completions", map[string]string{"Authorization": "Bearer " + key}, body, &resp); err != nil {
			return "", err
		}
		if resp.Error != nil {
			return "", fmt.Errorf("provider error: %s", resp.Error.Message)
		}
		if len(resp.Choices) == 0 {
			return "", fmt.Errorf("provider returned no choices")
		}
		msg := resp.Choices[0].Message
		if len(msg.ToolCalls) == 0 {
			return msg.Content, nil
		}
		msgs = append(msgs, msg) // assistant turn carrying the tool calls
		for _, tc := range msg.ToolCalls {
			args := map[string]interface{}{}
			_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
			result, err := call(tc.Function.Name, args)
			if err != nil {
				result = "error: " + err.Error()
			}
			msgs = append(msgs, oaMessage{Role: "tool", ToolCallID: tc.ID, Content: result})
		}
	}
	return "", fmt.Errorf("stopped after %d tool rounds without a final answer", maxToolIters)
}

// --- Gemini ---

type gemContent struct {
	Role  string    `json:"role,omitempty"`
	Parts []gemPart `json:"parts"`
}

type gemPart struct {
	Text             string               `json:"text,omitempty"`
	FunctionCall     *gemFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *gemFunctionResponse `json:"functionResponse,omitempty"`
}

type gemFunctionCall struct {
	Name string                 `json:"name"`
	Args map[string]interface{} `json:"args"`
}

type gemFunctionResponse struct {
	Name     string                 `json:"name"`
	Response map[string]interface{} `json:"response"`
}

func mcpToolsToGemini(tools []map[string]interface{}) map[string]interface{} {
	decls := make([]map[string]interface{}, 0, len(tools))
	for _, t := range tools {
		decls = append(decls, map[string]interface{}{
			"name":        t["name"],
			"description": t["description"],
			"parameters":  t["inputSchema"],
		})
	}
	return map[string]interface{}{"function_declarations": decls}
}

func runGeminiToolLoop(ctx context.Context, key, model string, contents []gemContent, toolsDecl map[string]interface{}, call toolCaller) (string, error) {
	url := "https://generativelanguage.googleapis.com/v1beta/models/" + model + ":generateContent?key=" + key
	for iter := 0; iter < maxToolIters; iter++ {
		body := map[string]interface{}{"contents": contents, "tools": []interface{}{toolsDecl}}
		var resp struct {
			Candidates []struct {
				Content gemContent `json:"content"`
			} `json:"candidates"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := postJSON(ctx, url, nil, body, &resp); err != nil {
			return "", err
		}
		if resp.Error != nil {
			return "", fmt.Errorf("provider error: %s", resp.Error.Message)
		}
		if len(resp.Candidates) == 0 {
			return "", fmt.Errorf("provider returned no candidates")
		}
		parts := resp.Candidates[0].Content.Parts
		var calls []*gemFunctionCall
		var text strings.Builder
		for _, p := range parts {
			if p.FunctionCall != nil {
				calls = append(calls, p.FunctionCall)
			}
			text.WriteString(p.Text)
		}
		if len(calls) == 0 {
			return text.String(), nil
		}
		contents = append(contents, resp.Candidates[0].Content) // model turn with the calls
		respParts := make([]gemPart, 0, len(calls))
		for _, fc := range calls {
			result, err := call(fc.Name, fc.Args)
			if err != nil {
				result = "error: " + err.Error()
			}
			respParts = append(respParts, gemPart{FunctionResponse: &gemFunctionResponse{
				Name:     fc.Name,
				Response: map[string]interface{}{"result": result},
			}})
		}
		contents = append(contents, gemContent{Role: "user", Parts: respParts})
	}
	return "", fmt.Errorf("stopped after %d tool rounds without a final answer", maxToolIters)
}

// postJSON sends body as JSON to url and decodes the response into out.
func postJSON(ctx context.Context, url string, headers map[string]string, body, out interface{}) error {
	buf, err := json.Marshal(body)
	if err != nil {
		return err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}
	resp, err := llmHTTP.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("provider HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return json.Unmarshal(data, out)
}
