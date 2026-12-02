// modelcheck probes the built-in Messages adapter through the public SDK.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	agent "github.com/shubolab/superagent"
)

const requestLimit = 3

const helpText = `Usage: modelcheck [options]

Without -live, run a local HTTP/SSE fixture without reading credentials.
Live probes require explicit -endpoint, -model and -credential-env.
At most 3 generation requests and 1 effect-free local tool invocation; no retries.

  -live                       Enable the explicitly configured endpoint
  -endpoint URL               HTTPS Messages base URL (HTTP only for loopback IPs)
  -model ID                   Provider model ID
  -credential-env NAME        Environment variable holding the credential
  -auth api-key|bearer        Authentication mode (default api-key)
  -timeout DURATION           Total deadline, 100ms..1m (default 15s)
  -max-output-tokens N        Per generation, 16..1024 (default 128)
  -max-input-bytes N          Per Run, 1024..65536 (default 16384)
  -max-output-bytes N         Per Run, 256..16384 (default 4096)
  -h, -help                   Show this help without starting a probe

Reports contain capability status and observed usage, no raw content or endpoint.
Exit: 0 pass/help; 1 probe failure; 2 invalid setup; 3 inconclusive.
`

type options struct {
	live                            bool
	endpoint, model, credentialEnv  string
	auth                            string
	timeout                         time.Duration
	tokens, inputBytes, outputBytes uint64
}

type capability struct {
	Status string `json:"status"`
	Code   string `json:"code,omitempty"`
}

type report struct {
	Schema       int                     `json:"schema"`
	Mode         string                  `json:"mode"`
	Status       string                  `json:"status"`
	Code         string                  `json:"code,omitempty"`
	Requests     uint32                  `json:"generation_requests"`
	ToolCalls    uint32                  `json:"local_tool_calls"`
	Capabilities map[string]capability   `json:"capabilities"`
	Usage        map[string]*agent.Usage `json:"observed_usage,omitempty"`
	Limits       probeLimits             `json:"limits"`
}

type probeLimits struct {
	Requests    uint32 `json:"generation_requests"`
	Tokens      uint64 `json:"output_tokens_per_request"`
	InputBytes  uint64 `json:"input_bytes_per_run"`
	OutputBytes uint64 `json:"output_bytes_per_run"`
	TimeoutMS   int64  `json:"timeout_ms"`
}

func main() { os.Exit(execute(context.Background(), os.Args[1:], os.Stdout, os.LookupEnv)) }

// Every error path emits a fixed classification, never parser/provider text.
func execute(ctx context.Context, args []string, out io.Writer, lookup func(string) (string, bool)) int {
	opts, err := parseOptions(args)
	if errors.Is(err, flag.ErrHelp) {
		if _, err := io.WriteString(out, helpText); err != nil {
			return 1
		}
		return 0
	}
	r := report{Schema: 1, Mode: "fixture", Status: "fail", Capabilities: map[string]capability{
		"text_stream": {Status: "not_tested"}, "usage": {Status: "not_tested"},
		"client_tools": {Status: "not_tested"}, "count_tokens": {Status: "not_tested"},
		"signed_thinking": {Status: "not_tested"},
	}}
	if opts.live {
		r.Mode = "live"
	}
	code := 2
	if err != nil {
		r.Code = "invalid_config"
	} else {
		r.Limits = probeLimits{requestLimit, opts.tokens, opts.inputBytes, opts.outputBytes, opts.timeout.Milliseconds()}
		credential := "fixture-key"
		if opts.live {
			var ok bool
			credential, ok = lookup(opts.credentialEnv)
			if !ok || credential == "" || len(credential) > 4096 || !clean(credential) || strings.TrimSpace(credential) != credential {
				r.Code = "credential_unavailable"
				return writeReport(out, r, code)
			}
		} else {
			server := newFixture()
			defer server.Close()
			opts.endpoint, opts.model = server.URL, "fixture-model"
		}
		code = probe(ctx, opts, credential, &r)
	}
	return writeReport(out, r, code)
}

func writeReport(out io.Writer, r report, code int) int {
	if json.NewEncoder(out).Encode(r) != nil {
		return 1
	}
	return code
}

func parseOptions(args []string) (options, error) {
	var o options
	f := flag.NewFlagSet("modelcheck", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.BoolVar(&o.live, "live", false, "explicitly enable a configured remote endpoint")
	f.StringVar(&o.endpoint, "endpoint", "", "explicit Messages base URL; live only")
	f.StringVar(&o.model, "model", "", "explicit provider model ID; live only")
	f.StringVar(&o.credentialEnv, "credential-env", "", "environment variable containing the credential; live only")
	f.StringVar(&o.auth, "auth", "api-key", "api-key or bearer")
	f.DurationVar(&o.timeout, "timeout", 15*time.Second, "total probe deadline (100ms..1m)")
	f.Uint64Var(&o.tokens, "max-output-tokens", 128, "output tokens per generation (16..1024)")
	f.Uint64Var(&o.inputBytes, "max-input-bytes", 16<<10, "input byte budget per Run (1024..65536)")
	f.Uint64Var(&o.outputBytes, "max-output-bytes", 4<<10, "output byte budget per Run (256..16384)")
	bad := errors.New("invalid_config")
	parseErr := f.Parse(args)
	if errors.Is(parseErr, flag.ErrHelp) {
		return o, flag.ErrHelp
	}
	if parseErr != nil || f.NArg() != 0 || o.timeout < 100*time.Millisecond || o.timeout > time.Minute ||
		o.tokens < 16 || o.tokens > 1024 || o.inputBytes < 1024 || o.inputBytes > 64<<10 ||
		o.outputBytes < 256 || o.outputBytes > 16<<10 || (o.auth != "api-key" && o.auth != "bearer") {
		return o, bad
	}
	if !o.live {
		if o.endpoint != "" || o.model != "" || o.credentialEnv != "" || o.auth != "api-key" {
			return o, bad
		}
		return o, nil
	}
	if !validEndpoint(o.endpoint) || len(o.model) == 0 || len(o.model) > 180 || !clean(o.model) ||
		strings.IndexFunc(o.model, unicode.IsSpace) >= 0 || !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`).MatchString(o.credentialEnv) {
		return o, bad
	}
	return o, nil
}

func clean(s string) bool { return utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0 }

func validEndpoint(endpoint string) bool {
	if len(endpoint) == 0 || len(endpoint) > 2048 || !clean(endpoint) || strings.IndexFunc(endpoint, unicode.IsSpace) >= 0 {
		return false
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	if u.Scheme == "https" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "http" && ip != nil && ip.IsLoopback()
}

type credential string

func (c credential) Resolve(context.Context, string) (string, error) { return string(c), nil }

type countedProvider struct {
	agent.ModelProvider
	calls atomic.Uint32
}

func (p *countedProvider) Generate(ctx context.Context, req agent.ModelRequest) (agent.ModelStream, error) {
	for {
		n := p.calls.Load()
		if n >= requestLimit {
			return nil, agent.ErrModelResponseProtocol
		}
		if p.calls.CompareAndSwap(n, n+1) {
			break
		}
	}
	return p.ModelProvider.Generate(ctx, req)
}

type probeTool struct{ calls atomic.Uint32 }

func (t *probeTool) Invoke(_ context.Context, req agent.ToolRequest) (agent.ToolResult, error) {
	t.calls.Add(1)
	return agent.ToolResult{RunID: req.RunID, CallID: req.CallID, State: agent.ToolExecutionKnown,
		Completion: &agent.ToolCompletion{Outcome: agent.ToolSucceeded, Content: "probe-ok"}}, nil
}

func ptr[T any](v T) *T { return &v }

func probe(parent context.Context, o options, key string, r *report) int {
	ctx, cancel := context.WithTimeout(parent, o.timeout)
	defer cancel()
	auth := agent.AnthropicAuthAPIKey
	if o.auth == "bearer" {
		auth = agent.AnthropicAuthBearer
	}
	b, err := agent.NewModelBindings(ctx, agent.ModelFactoryConfig{
		Providers: map[agent.ProviderRef]agent.ProviderConfig{"probe": {Adapter: "messages", Endpoint: o.endpoint, CredentialRef: "probe"}},
		Models:    map[agent.ModelRef]agent.ModelBindingConfig{"probe": {Provider: "probe", ModelID: o.model}},
		Adapters:  map[string]agent.ModelAdapter{"messages": agent.NewAnthropicMessagesAdapterWithOptions(agent.AnthropicMessagesOptions{MaxOutputTokens: o.tokens, Authentication: auth})},
	}, credential(key))
	if err != nil {
		r.Code = "setup_failed"
		return 1
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), time.Second)
		defer closeCancel()
		_ = b.Close(closeCtx)
	}()
	p := &countedProvider{ModelProvider: b.LocalModels()["probe"]}
	tool := &probeTool{}
	defer func() { r.Requests, r.ToolCalls = p.calls.Load(), tool.calls.Load() }()
	budget := agent.Budget{Timeout: ptr(o.timeout), MaxModelRequests: ptr(uint64(2)), MaxModelInputBytes: ptr(o.inputBytes),
		MaxOutputBytes: ptr(o.outputBytes), MaxToolRequests: ptr(uint64(1)), MaxToolScanBytes: ptr(uint64(1))}
	m, err := agent.NewMesh(agent.MeshConfig{
		LocalModels: map[agent.ModelRef]agent.ModelProvider{"probe": p},
		LocalRunners: map[agent.RunnerRef]agent.RunnerConfig{"probe": {AllowedModels: map[agent.SubjectID][]agent.ModelRef{"probe": {"probe"}},
			DefaultBudget: budget, BudgetCaps: budget, ObserveBufferBytes: 64 << 10, ResultRetention: time.Minute,
			AllowedTools: map[agent.SubjectID]map[agent.ToolRef]agent.ToolPermission{"probe": {"probe": {}}}}},
		LocalTools: map[agent.ToolRef]agent.LocalToolBinding{"probe": {Tool: tool, Spec: agent.ToolSpec{Description: "Returns probe-ok without any external effects.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`), Limits: agent.ToolLimits{MaxResultBytes: 1024}}}},
		ResolveCaller: func(context.Context) (agent.SubjectID, error) { return "probe", nil },
	})
	if err != nil {
		r.Code = "setup_failed"
		return 1
	}
	client, err := agent.NewClient(m, "probe")
	if err != nil {
		r.Code = "setup_failed"
		return 1
	}
	text, deltas, err := runProbe(ctx, client, agent.StartRequest{ID: "text", Model: "probe", Input: agent.UserMessage{Text: "Reply with a short plain text greeting."}, Budget: agent.Budget{MaxModelRequests: ptr(uint64(1))}})
	if text.Usage != nil {
		r.Usage = map[string]*agent.Usage{"text": text.Usage}
	}
	if err != nil || text.Outcome != agent.Succeeded {
		c := classify(ctx, text, err)
		r.Capabilities["text_stream"], r.Code, r.Status = c, c.Code, c.Status
		return exitStatus(r.Status)
	}
	r.Capabilities["text_stream"] = capability{Status: "pass"}
	if deltas == 0 {
		r.Capabilities["text_stream"] = capability{Status: "inconclusive", Code: "no_text_delta"}
	}
	r.Capabilities["usage"] = capability{Status: "pass"}
	if text.Usage == nil {
		r.Capabilities["usage"] = capability{Status: "inconclusive", Code: "usage_absent"}
	}
	result, _, err := runProbe(ctx, client, agent.StartRequest{ID: "tool", Model: "probe", Tools: []agent.ToolRef{"probe"},
		Input: agent.UserMessage{Text: "Call the probe tool exactly once with an empty object. After receiving its result, reply with a short acknowledgment."}})
	if result.Usage != nil {
		if r.Usage == nil {
			r.Usage = make(map[string]*agent.Usage)
		}
		r.Usage["tool"] = result.Usage
	}
	if err != nil || result.Outcome != agent.Succeeded {
		r.Capabilities["client_tools"] = classify(ctx, result, err)
	} else if tool.calls.Load() != 1 || !hasToolResult(result) {
		r.Capabilities["client_tools"] = capability{Status: "inconclusive", Code: "tool_roundtrip_not_observed"}
	} else {
		r.Capabilities["client_tools"] = capability{Status: "pass"}
	}
	r.Status = "pass"
	for _, name := range []string{"text_stream", "usage", "client_tools"} {
		c := r.Capabilities[name]
		if c.Status == "fail" {
			r.Status, r.Code = "fail", c.Code
			break
		}
		if c.Status == "inconclusive" {
			r.Status, r.Code = "inconclusive", c.Code
		}
	}
	return exitStatus(r.Status)
}

func runProbe(ctx context.Context, client *agent.Client, req agent.StartRequest) (agent.Result, int, error) {
	run, err := client.Start(ctx, req)
	if err != nil {
		return agent.Result{}, 0, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = run.Cancel(cleanup)
		_, _ = run.Wait(cleanup)
	}()
	stream, err := run.Observe(ctx)
	if err != nil {
		return agent.Result{}, 0, err
	}
	defer stream.Close()
	deltas := 0
	for {
		event, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return agent.Result{}, deltas, err
		}
		if event.Kind == agent.EventTextDelta && event.TextDelta != "" {
			deltas++
		}
	}
	result, err := run.Wait(ctx)
	return result, deltas, err
}

func hasToolResult(r agent.Result) bool {
	for _, msg := range r.Messages {
		if msg.Tool != nil && msg.Tool.Tool == "probe" && msg.Tool.Result.State == agent.ToolExecutionKnown && msg.Tool.Result.Completion != nil &&
			msg.Tool.Result.Completion.Outcome == agent.ToolSucceeded && msg.Tool.Result.Completion.Content == "probe-ok" {
			return true
		}
	}
	return false
}

func classify(ctx context.Context, r agent.Result, err error) capability {
	code := "probe_failed"
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || r.Outcome == agent.TimedOut {
		code = "timeout"
	}
	if r.Stop != nil {
		switch r.Stop.Code {
		case agent.StopModelAuthFailed:
			code = "auth_failed"
		case agent.StopModelPaymentRequired:
			code = "payment_required"
		case agent.StopModelNotFound:
			code = "model_not_found"
		case agent.StopModelRateLimited:
			code = "rate_limited"
		case agent.StopModelOverloaded:
			code = "overloaded"
		case agent.StopModelTruncated:
			code = "truncated_stream"
		case agent.StopModelProtocol:
			code = "invalid_protocol"
		case agent.StopModelRefused, agent.StopModelPaused:
			return capability{Status: "inconclusive", Code: "model_declined"}
		}
	}
	if r.Outcome == agent.BudgetExceeded {
		return capability{Status: "inconclusive", Code: "budget_limit"}
	}
	return capability{Status: "fail", Code: code}
}

func exitStatus(status string) int {
	if status == "pass" {
		return 0
	}
	if status == "inconclusive" {
		return 3
	}
	return 1
}
