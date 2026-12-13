//go:build darwin || linux

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// 从用户配置启动真实终端，核对发给模型的请求和工具最终回执。
func TestConfigMessagesAndPlan(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	t.Setenv("HOME", s.root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(s.root, ".config"))
	t.Setenv("ANTHROPIC_MODEL", "")
	t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "")
	dir, err := os.UserConfigDir()
	must(t, err)
	path := filepath.Join(dir, "superagent", "config.yaml")
	must(t, os.MkdirAll(filepath.Dir(path), 0700))
	must(t, os.WriteFile(path, []byte(`model: configured-chat
language: 中文
effort: medium
max_output_tokens: 8192
permission_mode: plan
model_retries: 1
`), 0600))

	cli := s.startPair("", []string{"-coding", "-state-dir", s.state, "-workspace", s.workspace})
	cli.expect("[甲]", "计划模式 · 只读")
	cli.send("/config\r")
	frame := cli.expect("当前配置", "配置文件", "model: configured-chat", "max_output_tokens: 8192", "permission_mode: plan", "Esc 返回")
	rejectFrame(t, frame, "loopback-only")
	cli.send("\x1b")
	cli.expect("[甲]", "计划模式 · 只读")
	cli.send("review\r")
	first := s.wire.next("review")
	if r := first.request; r.Model != "configured-chat" || r.MaxTokens != 8192 || r.OutputConfig == nil || r.OutputConfig.Effort != "medium" || !strings.Contains(r.System, "中文") || !strings.Contains(r.System, "计划模式") {
		t.Fatalf("unexpected Messages options: %q, %d, %q", r.Model, r.MaxTokens, r.System)
	}

	// 流开始前明确限流可重试一次，重试不应重写提示或追加消息。
	first.reply <- wireReply{status: http.StatusTooManyRequests}
	retry := s.wire.next("review")
	if !reflect.DeepEqual(first.request, retry.request) {
		t.Fatal("retry changed the Messages request")
	}
	next, result := codingStep(t, s, cli, retry, "create", map[string]any{"path": "blocked", "content": "no"}, nil)
	if !result.IsError || !strings.Contains(result.Content, "approval_denied") {
		t.Fatalf("configured plan mode did not reject write: %+v", result)
	}
	next.answer("review done")
	cli.expect("[甲 · 已完成]", "review done")
	cli.stop(false)
	s.wire.count("", 3)
	if _, err := os.Stat(filepath.Join(s.workspace, "blocked")); !os.IsNotExist(err) {
		t.Fatalf("unexpected file in plan mode: %v", err)
	}
}
