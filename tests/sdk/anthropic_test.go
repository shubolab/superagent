//go:build darwin || linux

package superagent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shubolab/superagent"
)

type wireBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   string          `json:"content"`
	IsError   bool            `json:"is_error"`
}

type wireRequest struct {
	Model     string `json:"model"`
	MaxTokens uint64 `json:"max_tokens"`
	Stream    bool   `json:"stream"`
	System    string `json:"system"`
	Messages  []struct {
		Role    string      `json:"role"`
		Content []wireBlock `json:"content"`
	} `json:"messages"`
	Tools []json.RawMessage `json:"tools"`
}

func factoryAnthropic(t *testing.T, ctx context.Context, endpoint, id, key string) *superagent.ModelBindings {
	t.Helper()
	return factoryAnthropicWithAdapter(t, ctx, endpoint, id, key, superagent.NewAnthropicMessagesAdapter(256))
}

func factoryAnthropicWithAdapter(t *testing.T, ctx context.Context, endpoint, id, key string, adapter superagent.ModelAdapter) *superagent.ModelBindings {
	t.Helper()
	b, err := superagent.NewModelBindings(ctx, superagent.ModelFactoryConfig{
		Providers: map[superagent.ProviderRef]superagent.ProviderConfig{"claude": {
			Adapter: "anthropic", Endpoint: endpoint, CredentialRef: "claude-key",
		}},
		Models:   map[superagent.ModelRef]superagent.ModelBindingConfig{"chat": {Provider: "claude", ModelID: id}},
		Adapters: map[string]superagent.ModelAdapter{"anthropic": adapter},
	}, credentialFunc(func(_ context.Context, ref string) (string, error) {
		if ref != "claude-key" {
			return "", fmt.Errorf("unexpected credential reference")
		}
		return key, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close(context.Background()) })
	return b
}

func sse(w http.ResponseWriter, event, fields string) {
	fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", event, event, fields)
}

func messageStart(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	sse(w, "message_start", `,"message":{"type":"message","role":"assistant","content":[],"usage":{"input_tokens":5,"cache_read_input_tokens":3}}`)
}

func wireText(w http.ResponseWriter, index int, text string) {
	sse(w, "content_block_start", fmt.Sprintf(`,"index":%d,"content_block":{"type":"text","text":""}`, index))
	sse(w, "content_block_delta", fmt.Sprintf(`,"index":%d,"delta":{"type":"text_delta","text":%q}`, index, text))
	sse(w, "content_block_stop", fmt.Sprintf(`,"index":%d`, index))
}

func wireTool(w http.ResponseWriter, fragments ...string) {
	sse(w, "content_block_start", `,"index":1,"content_block":{"type":"tool_use","id":"toolu_fixture","name":"search","input":{}}`)
	for _, fragment := range fragments {
		data, _ := json.Marshal(fragment)
		sse(w, "content_block_delta", `,"index":1,"delta":{"type":"input_json_delta","partial_json":`+string(data)+`}`)
	}
	sse(w, "content_block_stop", `,"index":1`)
}

func messageFinal(w http.ResponseWriter, reason string) {
	sse(w, "message_delta", fmt.Sprintf(`,"delta":{"stop_reason":%q},"usage":{"output_tokens":11}`, reason))
	sse(w, "message_stop", "")
}

func TestAnthropicHTTPToolRoundTrip(t *testing.T) {
	ctx := hostContext(t, "alice")
	f := newSearchFixture(t)
	allowFinish := make(chan struct{})
	var requests atomic.Int32
	firstRequest, secondRequest := make(chan wireRequest, 1), make(chan wireRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" ||
			r.Header.Get("x-api-key") != "test-key" || r.Header.Get("anthropic-version") != "2023-06-01" {
			t.Error("wrong Messages route, method or authentication headers")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body wireRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch requests.Add(1) {
		case 1:
			firstRequest <- body
			messageStart(w)
			wireText(w, 0, "查找")
			wireTool(w, "", `{"path":"docs/`, `health.txt","query":"status"}`)
			sse(w, "message_delta", `,"delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":11}`)
			w.(http.Flusher).Flush()
			select {
			case <-allowFinish:
				sse(w, "message_stop", "")
			case <-r.Context().Done():
			}
		case 2:
			secondRequest <- body
			messageStart(w)
			wireText(w, 0, "服务状态为 ready。")
			messageFinal(w, "end_turn")
		default:
			t.Error("unexpected repeated supplier request")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	defer func() {
		select {
		case <-allowFinish:
		default:
			close(allowFinish)
		}
	}()
	f.cfg.LocalModels = factoryAnthropic(t, ctx, server.URL, "fixture-model", "test-key").LocalModels()
	run := start(t, ctx, newClient(t, f.cfg), f.request())
	defer run.Cancel(ctx)
	stream := observeRun(t, ctx, run)
	first := recv(t, ctx, firstRequest)
	if first.Model != "fixture-model" || !first.Stream || first.MaxTokens != 256 || first.System != "answer with evidence" ||
		len(first.Messages) != 1 || first.Messages[0].Role != "user" || len(first.Tools) != 1 {
		t.Fatalf("first request = %+v", first)
	}
	for _, kind := range []superagent.EventKind{superagent.EventRunStarted, superagent.EventTextDelta} {
		event, err := stream.Recv()
		if err != nil || event.Kind != kind {
			t.Fatalf("event = %+v, %v", event, err)
		}
	}
	if f.hits.Load() != 0 || requests.Load() != 1 {
		t.Fatal("execution preceded message_stop")
	}
	close(allowFinish)
	second := recv(t, ctx, secondRequest)
	if len(second.Messages) != 3 || second.Messages[1].Role != "assistant" || second.Messages[2].Role != "user" ||
		len(second.Messages[1].Content) != 2 || len(second.Messages[2].Content) != 1 || !reflect.DeepEqual(first.Tools, second.Tools) {
		t.Fatalf("second request = %+v", second)
	}
	tool, result := second.Messages[1].Content[1], second.Messages[2].Content[0]
	if tool.Type != "tool_use" || tool.ID != "toolu_fixture" || tool.Name != "search" || result.ToolUseID != tool.ID ||
		result.Type != "tool_result" || result.IsError || !strings.Contains(result.Content, "status=ready") {
		t.Fatalf("tool %s result %+v", tool.ID, result)
	}
	res := wait(t, ctx, run, superagent.Succeeded)
	if res.Answer.Text != "服务状态为 ready。" || len(res.Messages) != 4 ||
		res.Messages[2].Tool.Result.CallID != "anthropic:1:toolu_fixture" || f.hits.Load() != 1 ||
		f.env.scanned.Load() != 13 || res.Usage == nil || res.Usage.InputTokens != 16 || res.Usage.OutputTokens != 22 {
		t.Fatalf("result = %+v", res)
	}
	events := allRunEvents(t, stream)
	if len(events) != 6 || events[2].Kind != superagent.EventToolCompleted || events[len(events)-1].Outcome != superagent.Succeeded {
		t.Fatalf("events = %+v", events)
	}
}

func TestAnthropicHTTPIncompleteOrRejected(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reply   func(http.ResponseWriter)
		outcome superagent.RunOutcome
		stop    superagent.StopCode
	}{
		{"end missing", func(w http.ResponseWriter) {
			messageStart(w)
			wireText(w, 0, "working")
			wireTool(w, "{}")
		}, superagent.Failed, superagent.StopModelTruncated},
		{"invalid tool JSON", func(w http.ResponseWriter) {
			messageStart(w)
			wireText(w, 0, "working")
			wireTool(w, "{")
			messageFinal(w, "tool_use")
		}, superagent.Failed, superagent.StopModelProtocol},
		{"token truncation", func(w http.ResponseWriter) {
			messageStart(w)
			wireText(w, 0, "working")
			wireTool(w, "{")
			messageFinal(w, "max_tokens")
		}, superagent.Failed, superagent.StopModelTruncated},
		{"byte limit", func(w http.ResponseWriter) {
			messageStart(w)
			wireText(w, 0, strings.Repeat("a", 4097))
		}, superagent.BudgetExceeded, superagent.StopModelOutputLimit},
		{"frame limit", func(w http.ResponseWriter) {
			messageStart(w)
			sse(w, "ping", `,"padding":"`+strings.Repeat("a", 100<<10)+`"`)
		}, superagent.BudgetExceeded, superagent.StopModelOutputLimit},
		{"authentication", func(w http.ResponseWriter) {
			http.Error(w, "private provider message", http.StatusUnauthorized)
		}, superagent.Failed, superagent.StopModelAuthFailed},
		{"payment required", func(w http.ResponseWriter) {
			http.Error(w, "private provider message", http.StatusPaymentRequired)
		}, superagent.Failed, superagent.StopModelPaymentRequired},
		{"rate limit", func(w http.ResponseWriter) {
			http.Error(w, "private provider message", http.StatusTooManyRequests)
		}, superagent.Failed, superagent.StopModelRateLimited},
		{"overload during 200 response", func(w http.ResponseWriter) {
			messageStart(w)
			sse(w, "error", `,"error":{"type":"overloaded_error","message":"private provider message"}`)
		}, superagent.Failed, superagent.StopModelOverloaded},
		{"request size", func(w http.ResponseWriter) {
			http.Error(w, "private provider message", http.StatusRequestEntityTooLarge)
		}, superagent.Failed, superagent.StopModelInputLimit},
		{"refusal after tool preview", func(w http.ResponseWriter) {
			messageStart(w)
			wireText(w, 0, "unconfirmed preview")
			wireTool(w, `{"path":"docs/health.txt","query":"status"}`)
			messageFinal(w, "refusal")
		}, superagent.Failed, superagent.StopModelRefused},
		{"missing model", func(w http.ResponseWriter) {
			messageStart(w)
			sse(w, "error", `,"error":{"type":"not_found_error","message":"private provider message"}`)
		}, superagent.Failed, superagent.StopModelNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := hostContext(t, "alice")
			f := newSearchFixture(t)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				tc.reply(w)
			}))
			defer server.Close()
			f.cfg.LocalModels = factoryAnthropic(t, ctx, server.URL, "fixture-model", "test-key").LocalModels()
			r := start(t, ctx, newClient(t, f.cfg), f.request())
			res := wait(t, ctx, r, tc.outcome)
			if res.Stop == nil || res.Stop.Code != tc.stop || len(res.Messages) != 1 ||
				requests.Load() != 1 || f.hits.Load() != 0 {
				t.Fatalf("stop = %+v, attempts %d, tools %d, messages %d", res.Stop, requests.Load(), f.hits.Load(), len(res.Messages))
			}
		})
	}
}

func TestAnthropicInvalidToolInputDoesNotInvoke(t *testing.T) {
	for _, delta := range []struct {
		name, fields string
	}{
		{"missing", ``},
		{"null", `,"partial_json":null`},
		{"empty only", `,"partial_json":""`},
		{"not an object", `,"partial_json":"[1]"`},
	} {
		t.Run(delta.name, func(t *testing.T) {
			ctx := hostContext(t, "alice")
			var requests, invoked atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				messageStart(w)
				sse(w, "content_block_start", `,"index":0,"content_block":{"type":"tool_use","name":"probe","id":"fixture","input":{}}`)
				sse(w, "content_block_delta", `,"index":0,"delta":{"type":"input_json_delta"`+delta.fields+`}`)
				sse(w, "content_block_stop", `,"index":0`)
				messageFinal(w, "tool_use")
			}))
			defer server.Close()
			cfg := hostConfig(nil)
			cfg.LocalModels = factoryAnthropic(t, ctx, server.URL, "fixture-model", "test-key").LocalModels()
			runner := cfg.LocalRunners["main"]
			runner.AllowedTools = map[superagent.SubjectID]map[superagent.ToolRef]superagent.ToolPermission{"alice": {"probe": {}}}
			runner.DefaultBudget.MaxToolRequests = pointer(uint64(1))
			runner.BudgetCaps = runner.DefaultBudget
			cfg.LocalRunners["main"] = runner
			cfg.LocalTools = map[superagent.ToolRef]superagent.LocalToolBinding{"probe": {
				Spec: superagent.ToolSpec{InputSchema: json.RawMessage(`{"type":"object"}`), Limits: superagent.ToolLimits{MaxResultBytes: 512}},
				Tool: toolFunc(func(_ context.Context, req superagent.ToolRequest) (superagent.ToolResult, error) {
					invoked.Add(1)
					return superagent.ToolResult{RunID: req.RunID, CallID: req.CallID, State: superagent.ToolExecutionKnown,
						Completion: &superagent.ToolCompletion{Outcome: superagent.ToolSucceeded, Content: "called"}}, nil
				}),
			}}
			req := request("invalid-tool-delta")
			req.Tools = []superagent.ToolRef{"probe"}
			run := start(t, ctx, newClient(t, cfg), req)
			got := wait(t, ctx, run, superagent.Failed)
			if got.Stop == nil || got.Stop.Code != superagent.StopModelProtocol || len(got.Messages) != 1 || invoked.Load() != 0 || requests.Load() != 1 {
				t.Fatalf("invalid delta: stop %+v, messages %d, tools %d, requests %d", got.Stop, len(got.Messages), invoked.Load(), requests.Load())
			}
		})
	}
}

func TestAnthropicHTTPCancelClosesStream(t *testing.T) {
	ctx := hostContext(t, "alice")
	f := newSearchFixture(t)
	serverDone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		messageStart(w)
		wireText(w, 0, "draft")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(serverDone)
	}))
	defer server.Close()
	f.cfg.LocalModels = factoryAnthropic(t, ctx, server.URL, "fixture-model", "test-key").LocalModels()
	r := start(t, ctx, newClient(t, f.cfg), f.request())
	defer r.Cancel(ctx)
	stream := observeRun(t, ctx, r)
	defer stream.Close()
	for _, kind := range []superagent.EventKind{superagent.EventRunStarted, superagent.EventTextDelta} {
		if event, err := stream.Recv(); err != nil || event.Kind != kind {
			t.Fatalf("event = %+v, %v", event, err)
		}
	}
	if err := r.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	wait(t, ctx, r, superagent.Cancelled)
	recv(t, ctx, serverDone)
	if f.hits.Load() != 0 {
		t.Fatal("cancelled partial stream executed a tool")
	}
}

func liveAnthropicAdapter(maxTokens uint64, profiles map[string]superagent.AnthropicInputProfile) superagent.ModelAdapter {
	return superagent.NewAnthropicMessagesAdapterWithOptions(superagent.AnthropicMessagesOptions{
		MaxOutputTokens: maxTokens, InputProfiles: profiles,
		Authentication:  superagent.AnthropicAuthentication(os.Getenv("SUPERAGENT_ANTHROPIC_AUTH_MODE")),
		DiscardThinking: os.Getenv("SUPERAGENT_ANTHROPIC_DISCARD_THINKING") == "1",
	})
}

func TestAnthropicLiveSearch(t *testing.T) {
	if os.Getenv("SUPERAGENT_ANTHROPIC_LIVE") != "1" {
		t.Skip("set SUPERAGENT_ANTHROPIC_LIVE=1 to run the provider smoke test")
	}
	key, id := os.Getenv("ANTHROPIC_API_KEY"), os.Getenv("SUPERAGENT_ANTHROPIC_MODEL")
	if key == "" || id == "" {
		t.Fatal("configure ANTHROPIC_API_KEY and SUPERAGENT_ANTHROPIC_MODEL")
	}
	ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), callerKey{}, superagent.SubjectID("alice")), 60*time.Second)
	defer cancel()
	f := newSearchFixture(t)
	rc := f.cfg.LocalRunners["main"]
	rc.DefaultBudget.Timeout = pointer(45 * time.Second)
	rc.BudgetCaps.Timeout = rc.DefaultBudget.Timeout
	f.cfg.LocalRunners["main"] = rc
	b := factoryAnthropicWithAdapter(t, ctx, os.Getenv("SUPERAGENT_ANTHROPIC_BASE_URL"), id, key, liveAnthropicAdapter(512, nil))
	f.cfg.LocalModels = b.LocalModels()
	req := f.request()
	req.Instruction = "Call search exactly once for path docs/health.txt and query status. After the result, report the status in one sentence."
	req.Input.Text = "Look up the service status from the file."
	run := start(t, ctx, newClient(t, f.cfg), req)
	res := wait(t, ctx, run, superagent.Succeeded)
	if len(res.Messages) != 4 || f.hits.Load() != 1 || f.env.scanned.Load() != 13 ||
		!strings.Contains(strings.ToLower(res.Answer.Text), "ready") {
		t.Fatalf("unexpected live provider output: %s, tool runs %d", res.Outcome, f.hits.Load())
	}
	if res.Usage != nil {
		t.Logf("model=%s input_tokens=%d output_tokens=%d tool_calls=%d scanned_bytes=%d", id, res.Usage.InputTokens, res.Usage.OutputTokens, f.hits.Load(), f.env.scanned.Load())
	}
}

func TestAnthropicGatewayBearerAndThinking(t *testing.T) {
	ctx := hostContext(t, "alice")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/gateway/claude/v1/messages" || r.Header.Get("Authorization") != "Bearer mock-bearer" ||
			r.Header.Get("x-api-key") != "" {
			t.Error("gateway request did not honor scoped Bearer credentials and path")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body wireRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		messageStart(w)
		sse(w, "content_block_start", `,"index":0,"content_block":{"type":"thinking","thinking":""}`)
		sse(w, "content_block_delta", `,"index":0,"delta":{"type":"thinking_delta","thinking":"private reasoning"}`)
		sse(w, "content_block_delta", `,"index":0,"delta":{"type":"signature_delta","signature":"proof"}`)
		sse(w, "content_block_stop", `,"index":0`)
		if requests.Add(1) == 1 {
			wireTool(w, `{"path":"docs/health.txt","query":"status"}`)
			messageFinal(w, "tool_use")
			return
		}
		if len(body.Messages) != 3 || len(body.Messages[1].Content) != 1 ||
			body.Messages[1].Content[0].Type != "tool_use" || body.Messages[1].Content[0].ID != "toolu_fixture" ||
			body.Messages[2].Content[0].ToolUseID != "toolu_fixture" ||
			!strings.Contains(body.Messages[2].Content[0].Content, "status=ready") {
			t.Error("tool round trip included a hidden block or lost its receipt")
		}
		wireText(w, 1, "ready")
		messageFinal(w, "end_turn")
	}))
	defer server.Close()
	f := newSearchFixture(t)
	adapter := superagent.NewAnthropicMessagesAdapterWithOptions(superagent.AnthropicMessagesOptions{
		MaxOutputTokens: 256, Authentication: superagent.AnthropicAuthBearer, DiscardThinking: true,
	})
	b := factoryAnthropicWithAdapter(t, ctx, server.URL+"/gateway/claude", "test", "mock-bearer", adapter)
	f.cfg.LocalModels = b.LocalModels()
	run := start(t, ctx, newClient(t, f.cfg), f.request())
	got := wait(t, ctx, run, superagent.Succeeded)
	if requests.Load() != 2 || f.hits.Load() != 1 || got.Answer.Text != "ready" || len(got.Messages) != 4 ||
		got.Messages[1].Assistant.Text != "" {
		t.Fatalf("invalid compatible gateway result: %+v", got)
	}
	for _, event := range allRunEvents(t, observeRun(t, ctx, run)) {
		if strings.Contains(event.TextDelta, "private") {
			t.Error("private reasoning returned as observation")
		}
	}
}
