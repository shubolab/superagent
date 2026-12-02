package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
)

// The default exercises actual wire encoding/decoding, not a fake ModelProvider.
func newFixture() *httptest.Server {
	var calls atomic.Uint32
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model     string            `json:"model"`
			Stream    bool              `json:"stream"`
			MaxTokens uint64            `json:"max_tokens"`
			Tools     []json.RawMessage `json:"tools"`
			Messages  []struct {
				Role    string `json:"role"`
				Content []struct {
					Type      string `json:"type"`
					ID        string `json:"id"`
					Name      string `json:"name"`
					ToolUseID string `json:"tool_use_id"`
					Content   string `json:"content"`
				} `json:"content"`
			} `json:"messages"`
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		if err != nil || json.Unmarshal(body, &req) != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/messages" ||
			r.Header.Get("x-api-key") != "fixture-key" || req.Model != "fixture-model" || !req.Stream || req.MaxTokens < 16 || req.MaxTokens > 1024 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		n := calls.Add(1)
		if n > requestLimit || (n == 1 && len(req.Tools) != 0) || (n > 1 && len(req.Tools) != 1) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if n == 3 {
			if len(req.Messages) != 3 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			a, b := req.Messages[1], req.Messages[2]
			if a.Role != "assistant" || b.Role != "user" || len(a.Content) != 1 || len(b.Content) != 1 || a.Content[0].Type != "tool_use" ||
				a.Content[0].ID != "probe_call" || a.Content[0].Name != "probe" || b.Content[0].Type != "tool_result" || b.Content[0].ToolUseID != "probe_call" || b.Content[0].Content != "probe-ok" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		wireStart(w)
		if n == 2 {
			wireEvent(w, "content_block_start", `,"index":0,"content_block":{"type":"tool_use","id":"probe_call","name":"probe","input":{}}`)
			wireEvent(w, "content_block_delta", `,"index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}`)
			wireEvent(w, "content_block_stop", `,"index":0`)
			wireEnd(w, "tool_use")
		} else {
			wireText(w, "fixture-ready")
			wireEnd(w, "end_turn")
		}
	}))
}

func wireEvent(w http.ResponseWriter, kind, fields string) {
	fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", kind, kind, fields)
}
func wireStart(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	wireEvent(w, "message_start", `,"message":{"type":"message","role":"assistant","content":[],"usage":{"input_tokens":5}}`)
}
func wireText(w http.ResponseWriter, text string) {
	wireEvent(w, "content_block_start", `,"index":0,"content_block":{"type":"text","text":""}`)
	wireEvent(w, "content_block_delta", fmt.Sprintf(`,"index":0,"delta":{"type":"text_delta","text":%q}`, text))
	wireEvent(w, "content_block_stop", `,"index":0`)
}
func wireEnd(w http.ResponseWriter, reason string) {
	wireEvent(w, "message_delta", fmt.Sprintf(`,"delta":{"stop_reason":%q},"usage":{"output_tokens":3}`, reason))
	wireEvent(w, "message_stop", "")
}
