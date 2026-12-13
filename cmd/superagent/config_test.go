//go:build darwin || linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodingContextTokens(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "superagent", "config.yaml")
	must(t, os.Mkdir(filepath.Dir(path), 0700))
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "fixture")
	args := []string{"-config", path, "-model", "test", "-coding", "-workspace", t.TempDir(), "-state-dir", t.TempDir()}
	window := func() (uint64, error) {
		var result uint64
		err := runCommand(t.Context(), args, func(_ context.Context, a terminalAssembly) error {
			result = a.terminal.ContextTokens
			return nil
		})
		return result, err
	}
	for _, tc := range []struct {
		text string
		want uint64
	}{
		{"# 使用默认值\n", 128000},
		{"{}", 128000},
		{"context_tokens: 500000 # 当前模型\n", 500000},
		{"context_tokens: 16384", 16384},
		{"context_tokens: 0", 0},
	} {
		must(t, os.WriteFile(path, []byte(tc.text), 0600))
		got, err := window()
		if err != nil || got != tc.want {
			t.Errorf("%q: got %d, %v", tc.text, got, err)
		}
	}
	for _, text := range []string{
		"context_tokens:", "context_tokens: -1", "context_tokens: 16383", "context_tokens: 500000.7",
		"context_tokens: '500000'", "context_tokens: 500k", "context_tokens: [", "context_token: 500000",
		"context_tokens: 0\ncontext_tokens: 500000", "context_tokens: 0\n---\ncontext_tokens: 500000",
	} {
		must(t, os.WriteFile(path, []byte(text), 0600))
		if _, err := window(); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%q: expected error identifying %s, got %v", text, path, err)
		}
	}
}

func TestCodingContextStartup(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	t.Setenv("HOME", s.root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(s.root, ".config"))
	dir, err := os.UserConfigDir()
	must(t, err)
	path := filepath.Join(dir, "superagent", "config.yaml")
	must(t, os.MkdirAll(filepath.Dir(path), 0700))
	must(t, os.WriteFile(path, []byte("context_tokens: 500000\n"), 0600))
	s.file("config.yaml", "context_tokens: 32768\n")
	args := []string{"-model", "loopback-search", "-state-dir", s.state, "-coding", "-workspace", s.workspace}
	cli := s.startArgs("", args)
	cli.expect("500k 上下文预算", "手动审批")
	cli.stop(false)
	cli = s.startArgs("", append(args, "-context-tokens", "200000"))
	cli.expect("200k 上下文预算")
	cli.stop(false)
}

func TestConfigPrecedenceAndBudgets(t *testing.T) {
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "secret-credential")
	t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "fallback-model")
	path := filepath.Join(t.TempDir(), "settings.yaml")
	must(t, os.WriteFile(path, []byte(`model: file-model
base_url: https://file.invalid/secret-route
language: 中文
theme: light
permission_mode: accept_edits
max_output_tokens: 8192
context_tokens: 500000
compact_percent: 90
discard_thinking: true
timeout: 21m
command_timeout: 90s
model_retries: 2
parallel: 2
model_requests: 24
tool_requests: 50
history_bytes: 262144
input_bytes: 8388608
output_bytes: 131072
scan_bytes: 1048576
`), 0600))
	for _, source := range []string{"file", "env", "cli"} {
		t.Run(source, func(t *testing.T) {
			t.Setenv("ANTHROPIC_MODEL", "")
			t.Setenv("ANTHROPIC_BASE_URL", "")
			if source != "file" {
				t.Setenv("ANTHROPIC_MODEL", "env-model")
				t.Setenv("ANTHROPIC_BASE_URL", "https://env.invalid/secret-route")
			}
			args := []string{"-config", path, "-state-dir", t.TempDir(), "-coding", "-workspace", t.TempDir()}
			if source == "cli" {
				args = append(args, "-model", "cli-model", "-base-url", "https://cli.invalid/secret-route", "-model-retries=0", "-discard-thinking=false")
			}
			err := runCommand(t.Context(), args, func(_ context.Context, a terminalAssembly) error {
				ui := a.terminal
				runner := a.mesh.LocalRunners[localRunner]
				b := runner.DefaultBudget
				p := runner.ContextPolicies[ui.Request.Model]
				if ui.ModelID != source+"-model" || !strings.Contains(ui.Settings, "base_url: https://"+source+".invalid") ||
					strings.Contains(ui.Settings, "secret-") || ui.ConfigPath != path || ui.Theme != "light" ||
					ui.PermissionMode != "accept_edits" || ui.Store.MaxHistoryBytes != 262144 || ui.ContextTokens != 500000 {
					t.Fatalf("bad terminal settings: %s", ui.Settings)
				}
				if *b.Timeout != 21*time.Minute || *b.MaxModelRequests != 24 || *b.MaxToolRequests != 50 ||
					*b.MaxModelInputBytes != 8388608 || *b.MaxOutputBytes != 131072 || *b.MaxToolScanBytes != 1048576 ||
					runner.Scheduling.MaxActiveRuns != 2 || p.MaxOutputTokens != 8192 || p.Compaction.TriggerRatio != .9 ||
					p.Compaction.TargetRatio != .675 || !strings.Contains(ui.Settings, "command_timeout: 1m30s") {
					t.Fatalf("settings did not reach runtime: %s", ui.Settings)
				}
				if source == "cli" {
					if runner.ModelRetry != nil || !strings.Contains(ui.Settings, "discard_thinking: false") {
						t.Fatal("explicit zero/false lost")
					}
				} else if runner.ModelRetry == nil || runner.ModelRetry.MaxAttempts != 3 {
					t.Fatal("missing retries")
				}
				return nil
			})
			must(t, err)
		})
	}
}

func TestConfigRejectsInvalidSettings(t *testing.T) {
	t.Setenv("ANTHROPIC_MODEL", "")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	path := filepath.Join(t.TempDir(), "config.yaml")
	check := func() error {
		return runCommand(t.Context(), []string{"-config", path, "-coding", "-show-config"}, func(context.Context, terminalAssembly) error {
			t.Fatal("unexpected launch")
			return nil
		})
	}
	if err := check(); !os.IsNotExist(err) {
		t.Fatalf("missing explicit file: %v", err)
	}
	for _, text := range []string{
		"model: [a]", "model: ''", "language: |\n  one\n  two", "theme: pastel", "permission_mode: bypass",
		"dangerously_skip_permissions: true", "discard_thinking: yes", "effort: extreme", "base_url: https://user:secret@host/",
		"api_key: secret", "model_retries: 10", "parallel: 0", "parallel: -1", "parallel: 1.5", "timeout: 5000", "command_timeout: -2s",
		"compact_percent: 100", "compact_percent: 0", "max_output_tokens: 0", "context_tokens: 16384\nmax_output_tokens: 15360",
		"history_bytes: 1", "input_bytes: 0", "model_requests: 0", "output_bytes: 0", "tool_requests: 0123",
	} {
		must(t, os.WriteFile(path, []byte(text), 0600))
		if err := check(); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("expected safe error for %q, got %v", text, err)
		}
	}
}
