//go:build darwin || linux

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/shubolab/superagent"
)

func TestTerminalContextProfile(t *testing.T) {
	profile := contextProfile(128000)
	body := []byte(`{"content":"你好"}`)
	tokens, err := profile.CountTokens(t.Context(), body)
	if err != nil || tokens != uint64(len(body)) || profile.Kind != sdk.MeasurementEstimated ||
		profile.UseProviderCount || profile.Limits.WindowTokens != 128000 {
		t.Fatalf("unexpected local estimate: %d, %v, %+v", tokens, err, profile)
	}
	var cfg sdk.MeshConfig
	var runner sdk.RunnerConfig
	req := sdk.StartRequest{Model: "chat"}
	must(t, enableCompaction(t.TempDir(), &cfg, &runner, &req, 4096, 80))
	policy := runner.ContextPolicies[req.Model]
	if policy.MaxOutputTokens != 4096 || policy.CalibratedEstimateVersion != profile.Version ||
		policy.Compaction == nil || len(req.Tools) != 1 || req.Tools[0] != policy.Compaction.SourceTool {
		t.Fatalf("context policy: %+v, tools: %v", policy, req.Tools)
	}
	tool := cfg.LocalTools[req.Tools[0]]
	if _, ok := runner.AllowedTools[terminalSubject][req.Tools[0]]; !ok || !tool.Spec.NeedsContextSource || tool.Prepare == nil {
		t.Fatal("source tool lost its permission or contract")
	}
	if _, ok := tool.Tool.(sdk.ReceiptProvider); !ok {
		t.Fatal("source tool is not recoverable")
	}
}

func TestTerminalContextModes(t *testing.T) {
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "fixture")
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1")
	for _, tc := range []struct {
		name   string
		args   []string
		window uint64
		config string
	}{
		{"plain", nil, 0, "context_tokens: 500000"},
		{"explicit", []string{"-context-tokens", "16384"}, 16384, ""},
		{"coding", []string{"-coding", "-workspace", t.TempDir()}, 128000, ""},
		{"configured", []string{"-coding", "-workspace", t.TempDir()}, 500000, "context_tokens: 500000"},
		{"off in file", []string{"-coding", "-workspace", t.TempDir()}, 0, "context_tokens: 0"},
		{"disabled", []string{"-coding", "-workspace", t.TempDir(), "-context-tokens", "0"}, 0, "context_tokens: 500000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			if tc.config != "" {
				dir, err := os.UserConfigDir()
				must(t, err)
				dir = filepath.Join(dir, "superagent")
				must(t, os.MkdirAll(dir, 0700))
				must(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(tc.config), 0600))
			}
			args := append([]string{"-model", "test", "-state-dir", t.TempDir()}, tc.args...)
			err := runCommand(t.Context(), args, func(_ context.Context, a terminalAssembly) error {
				req := a.terminal.Request
				runner := a.mesh.LocalRunners[localRunner]
				meter, metered := a.mesh.LocalModels[req.Model].(sdk.ModelInputMeter)
				on := tc.window != 0
				if a.terminal.ContextTokens != tc.window || metered != on || metered && meter.ContextLimits().WindowTokens != tc.window ||
					(runner.ContextPolicies[req.Model].Compaction != nil) != on || slices.Contains(req.Tools, "original_context") != on {
					t.Fatalf("wrong context assembly: metered=%v, tools=%v", metered, req.Tools)
				}
				_, err := sdk.NewMesh(a.mesh)
				return err
			})
			must(t, err)
		})
	}
}

func TestTerminalCompactionRecoversSignedSearch(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	args := []string{"-model", "loopback-search", "-state-dir", s.state, "-workspace", s.workspace, "-context-tokens", "16384"}
	old := s.startPair("hold-prepare", args)
	old.ready()
	old.send("keep constraints\r")
	original := strings.Repeat("context ", 1150)
	s.wire.next("keep constraints").answer(original)
	old.expect("[甲 · 已完成]")
	old.send("continue\r")

	var summary *wireCall
	select {
	case summary = <-s.wire.calls:
	case <-time.After(8 * time.Second):
		t.Fatal("missing summary request")
	}
	var sources []struct{ Ref, Original string }
	if len(summary.request.Tools) != 0 || json.Unmarshal([]byte(summary.request.lastUser()), &sources) != nil ||
		len(sources) != 1 || sources[0].Original != original || sources[0].Ref == "" {
		t.Fatal("summary did not contain the original assistant response")
	}
	entries, err := json.Marshal([]sdk.ContextSummaryEntry{{Section: "decisions", Text: "saved",
		Sources: []sdk.ContextSourceRef{sdk.ContextSourceRef(sources[0].Ref)}}})
	must(t, err)
	summary.answer(string(entries))
	main := s.wire.next("continue")
	if len(main.request.Tools) != 2 || main.request.Tools[0].Name != "search" || main.request.Tools[1].Name != "original_context" ||
		len(main.request.Messages) != 3 || !strings.Contains(main.request.Messages[0].Content[0].Text, sources[0].Ref) ||
		main.request.Messages[1].Content[0].Text != "keep constraints" {
		t.Fatal("compaction lost an existing tool, original user input or source reference")
	}
	main.reply <- wireReply{prefix: signedSearch("signed_compact")}
	s.awaitProbe("prepare-ready")
	idx, err := s.store("甲").Load()
	must(t, err)
	if idx.Pending == nil {
		t.Fatal("missing pending search")
	}
	id := idx.Pending.Request.ID
	old.stop(true)

	resumed := s.startPair("probe", args)
	resumed.expect("[甲 · 可继续]", "RunID "+string(id))
	resumed.send("\r")
	final := s.wire.next("continue")
	assertSignedTurn(t, final, 3, "signed_compact")
	if !reflect.DeepEqual(main.request.Messages, final.request.Messages[:3]) {
		t.Fatal("signed continuation did not retain its compacted prefix")
	}
	final.answer("continued")
	resumed.expect("[甲 · 已完成]", "continued")
	resumed.stop(false)
	record := s.checkpoint(id)
	verifyRun(t, record, id, sdk.Succeeded, 3)
	if len(record.Result.ContextCompactions) != 1 || record.Result.ContextCompactions[0].Selection != "summary" {
		t.Fatalf("unexpected diagnostics: %+v", record.Result.ContextCompactions)
	}
	s.wire.count("", 4)
	s.probeCount("execute", id, 1)
	s.index("甲", 2, "")
}
