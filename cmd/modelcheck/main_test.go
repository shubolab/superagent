package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func invoke(t *testing.T, args []string, lookup func(string) (string, bool)) (report, int, string) {
	t.Helper()
	var out bytes.Buffer
	code := execute(t.Context(), args, &out, lookup)
	var r report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("non-JSON report: %v", err)
	}
	return r, code, out.String()
}

func liveArgs(endpoint string) []string {
	return []string{"-live", "-endpoint", endpoint, "-model", "fixture-model", "-credential-env", "PROBE_KEY"}
}

func TestHelpNeverStartsProbeOrReadsCredentials(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"-help"}, {"--help"}, {"-live", "-h"}} {
		var out bytes.Buffer
		code := execute(t.Context(), args, &out, func(string) (string, bool) { t.Fatal("help read credentials"); return "", false })
		if code != 0 || out.String() != helpText {
			t.Fatalf("help: %d / %s", code, out.String())
		}
	}
}

func TestDefaultFixtureUsesPublicSDKWithoutCredentials(t *testing.T) {
	r, code, raw := invoke(t, nil, func(string) (string, bool) { t.Fatal("fixture read an environment credential"); return "", false })
	if code != 0 || r.Mode != "fixture" || r.Status != "pass" || r.Requests != 3 || r.ToolCalls != 1 || r.Limits.Requests != 3 {
		t.Fatalf("code=%d report=%s", code, raw)
	}
	for _, name := range []string{"text_stream", "usage", "client_tools"} {
		if r.Capabilities[name].Status != "pass" {
			t.Fatalf("%s: %+v", name, r.Capabilities[name])
		}
	}
	for _, name := range []string{"count_tokens", "signed_thinking"} {
		if r.Capabilities[name].Status != "not_tested" {
			t.Fatalf("unobserved capability claimed: %s", name)
		}
	}
	if r.Usage["text"] == nil || r.Usage["text"].InputTokens != 5 || r.Usage["tool"] == nil || r.Usage["tool"].InputTokens != 10 {
		t.Fatalf("lost authoritative usage: %+v", r.Usage)
	}
	for _, private := range []string{"fixture-key", "fixture-ready", "fixture-model", "probe-ok", "http://", "Authorization"} {
		if strings.Contains(raw, private) {
			t.Fatalf("report exposed %q", private)
		}
	}
}

func TestConfigurationRejectedBeforeCredentialOrNetwork(t *testing.T) {
	var requests atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer s.Close()
	for _, args := range [][]string{
		{"-endpoint", s.URL}, {"-live"}, {"-live", "-endpoint", s.URL},
		{"-live", "-endpoint", s.URL, "-model", "model"},
		{"-credential", "secret-that-must-not-be-printed"}, {"-timeout", "99ms"}, {"-timeout", "61s"},
		{"-max-output-tokens", "0"}, {"-max-output-tokens", "1025"},
		{"-max-output-bytes", "16385"}, {"-max-input-bytes", "65537"}, {"-auth", "bearer"}, {"unexpected"},
	} {
		r, code, raw := invoke(t, args, func(string) (string, bool) { t.Fatal("invalid config read credentials"); return "", false })
		if code != 2 || r.Code != "invalid_config" || r.Requests != 0 || strings.Contains(raw, "secret-that") {
			t.Fatalf("args rejected incorrectly: %v / %d / %s", args, code, raw)
		}
	}
	for _, endpoint := range []string{"http://example.com", "https://user:password@example.com", "https://example.com?key=secret", "https://example.com?", "https://example.com#secret", "https://example.com:99999", "https://example.com/\nsecret", "file:///tmp/probe"} {
		r, code, _ := invoke(t, liveArgs(endpoint), func(string) (string, bool) { t.Fatal("unsafe endpoint read credentials"); return "", false })
		if code != 2 || r.Code != "invalid_config" {
			t.Fatalf("accepted endpoint %q", endpoint)
		}
	}
	for _, value := range []string{"model\nsecret", "model name", strings.Repeat("a", 181)} {
		args := liveArgs(s.URL)
		args[4] = value
		if _, code, _ := invoke(t, args, func(string) (string, bool) { t.Fatal("invalid model read credentials"); return "", false }); code != 2 {
			t.Fatal("accepted invalid model")
		}
	}
	if requests.Load() != 0 {
		t.Fatal("invalid configuration dispatched a request")
	}
}

func TestLiveRequiresExplicitCredentialAndDoesNotEchoIt(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "private-provider-body", http.StatusUnauthorized)
	}))
	defer s.Close()
	for _, key := range []string{"", "\nsecret", " secret", strings.Repeat("s", 4097)} {
		r, code, raw := invoke(t, liveArgs(s.URL), func(name string) (string, bool) {
			if name != "PROBE_KEY" {
				t.Fatal("wrong credential ref")
			}
			return key, true
		})
		if code != 2 || r.Code != "credential_unavailable" || strings.Contains(raw, "secret") {
			t.Fatalf("credential rejection: %d %s", code, raw)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("missing credential caused a request")
	}
	r, code, raw := invoke(t, liveArgs(s.URL), func(string) (string, bool) { return "secret-api-key", true })
	if code != 1 || r.Code != "auth_failed" || r.Requests != 1 || calls.Load() != 1 || strings.Contains(raw, "private-provider-body") || strings.Contains(raw, "secret-api-key") || strings.Contains(raw, s.URL) {
		t.Fatalf("live error not bounded/redacted: %d %s", code, raw)
	}
}

func TestOperationalAndStreamFailuresNeverRetry(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		serve      func(http.ResponseWriter, *http.Request)
	}{
		{"429", "rate_limited", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "private-429", 429) }},
		{"529", "overloaded", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "private-529", 529) }},
		{"503", "probe_failed", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "private-503", 503) }},
		{"truncated", "truncated_stream", func(w http.ResponseWriter, _ *http.Request) { wireStart(w); wireText(w, "private-draft") }},
		{"invalid", "invalid_protocol", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: private-invalid-json\n\n")
		}},
		{"stream-limit", "rate_limited", func(w http.ResponseWriter, _ *http.Request) {
			wireStart(w)
			wireEvent(w, "error", `,"error":{"type":"rate_limit_error","message":"private-error-body"}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { calls.Add(1); tc.serve(w, req) }))
			defer s.Close()
			r, code, raw := invoke(t, liveArgs(s.URL), func(string) (string, bool) { return "fixture-key", true })
			if code != 1 || r.Code != tc.want || r.Requests != 1 || calls.Load() != 1 || strings.Contains(raw, "private-") {
				t.Fatalf("failure or retry boundary: %d / %d / %s", code, calls.Load(), raw)
			}
		})
	}
}

func TestToolPromptIsNotAProtocolPromise(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		wireStart(w)
		wireText(w, "No tool requested.")
		wireEnd(w, "end_turn")
	}))
	defer s.Close()
	r, code, raw := invoke(t, liveArgs(s.URL), func(string) (string, bool) { return "fixture-key", true })
	if code != 3 || r.Capabilities["client_tools"].Status != "inconclusive" || r.Requests != 2 || calls.Load() != 2 || r.ToolCalls != 0 {
		t.Fatalf("prompt refusal treated as incompatibility: %d %s", code, raw)
	}
}

func TestTotalRequestBudgetAndOutputLimit(t *testing.T) {
	for _, flood := range []bool{false, true} {
		t.Run(fmt.Sprint(flood), func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := calls.Add(1)
				wireStart(w)
				if flood {
					wireText(w, strings.Repeat("x", 20000))
					wireEnd(w, "end_turn")
					return
				}
				if n == 1 {
					wireText(w, "ready")
					wireEnd(w, "end_turn")
					return
				}
				wireEvent(w, "content_block_start", fmt.Sprintf(`,"index":0,"content_block":{"type":"tool_use","id":"call%d","name":"probe","input":{}}`, n))
				wireEvent(w, "content_block_delta", `,"index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}`)
				wireEvent(w, "content_block_stop", `,"index":0`)
				wireEnd(w, "tool_use")
			}))
			defer s.Close()
			r, code, raw := invoke(t, liveArgs(s.URL), func(string) (string, bool) { return "fixture-key", true })
			want := int32(3)
			if flood {
				want = 1
			}
			if code != 3 || r.Code != "budget_limit" || calls.Load() != want || r.Requests != uint32(want) || r.ToolCalls > 1 {
				t.Fatalf("budget escaped: %d / %d / %s", code, calls.Load(), raw)
			}
		})
	}
}

func TestTimeoutAndRedirectAreBounded(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		var requests atomic.Int32
		release := make(chan struct{})
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer s.Close()
		defer close(release)
		args := append(liveArgs(s.URL), "-timeout", "100ms")
		start := time.Now()
		r, code, raw := invoke(t, args, func(string) (string, bool) { return "fixture-key", true })
		if code != 1 || r.Code != "timeout" || requests.Load() != 1 || time.Since(start) > 3*time.Second {
			t.Fatalf("timeout failed: %d %s", code, raw)
		}
	})
	t.Run("redirect", func(t *testing.T) {
		var followed atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Add(1) }))
		defer target.Close()
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		}))
		defer s.Close()
		r, code, raw := invoke(t, liveArgs(s.URL), func(string) (string, bool) { return "fixture-key", true })
		if code != 1 || followed.Load() != 0 || r.Requests != 1 {
			t.Fatalf("redirect followed: %d %s", code, raw)
		}
	})
}

func TestExplicitLiveLoopbackAndBearer(t *testing.T) {
	fixture := newFixture()
	defer fixture.Close()
	r, code, raw := invoke(t, liveArgs(fixture.URL), func(string) (string, bool) { return "fixture-key", true })
	if code != 0 || r.Mode != "live" || r.Requests != 3 {
		t.Fatalf("live option plumbing: %d %s", code, raw)
	}
	var bearer atomic.Bool
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer.Store(r.Header.Get("Authorization") == "Bearer fixture-key" && r.Header.Get("x-api-key") == "")
		http.Error(w, "", http.StatusUnauthorized)
	}))
	defer s.Close()
	args := append(liveArgs(s.URL), "-auth", "bearer")
	invoke(t, args, func(string) (string, bool) { return "fixture-key", true })
	if !bearer.Load() {
		t.Fatal("bearer option was not applied")
	}
}

func TestCancelledParentMakesNoRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if code := execute(ctx, nil, &out, func(string) (string, bool) { t.Fatal("read environment"); return "", false }); code != 1 {
		t.Fatal(code)
	}
	var r report
	if json.Unmarshal(out.Bytes(), &r) != nil || r.Requests != 0 {
		t.Fatalf("cancelled probe dispatched: %s", out.String())
	}
}
