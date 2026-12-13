//go:build darwin || linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBypassRequiresCodingWorkspace(t *testing.T) {
	for _, args := range [][]string{{"-workspace", t.TempDir()}, {"-coding"}, {"-coding", "-workspace", ""}} {
		args = append(args, "-model", "test", "--dangerously-skip-permissions", "-state-dir", t.TempDir())
		err := runCommand(context.Background(), args, func(context.Context, terminalAssembly) error {
			t.Fatal("started Bypass without an explicit coding workspace")
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "-workspace") {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

// 除首条输入和末尾的本机命令外，不向 PTY 发送任何按键。每一步都必须产生真实回执。
func TestBypassCodingTools(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	args := []string{"-model", "loopback-search", "-coding", "-workspace", s.workspace, "-state-dir", s.state}
	cli := s.startPair("", append(args, "--dangerously-skip-permissions"))
	cli.expect("[甲]", "    乙\r\n", "Bypass")
	cli.send("change file\r")
	call := s.wire.next("change file")
	step := func(tool string, args map[string]any, want string) string {
		t.Helper()
		var result wireBlock
		call, result = codingStep(t, s, cli, call, tool, args, nil)
		if result.IsError || !strings.Contains(result.Content, want) {
			t.Fatalf("unexpected %s result: %+v", tool, result)
		}
		return result.Content
	}
	step("create", map[string]any{"path": "note", "content": "before"}, "写入")
	read := step("read", map[string]any{"path": "note"}, "before")
	hash := strings.TrimPrefix(strings.Fields(read)[0], "sha256=")
	step("edit", map[string]any{"path": "note", "sha256": hash, "old": "before", "new": "after"}, "写入")
	// 免审批只影响用户确认，不能用修改之前的摘要覆盖当前文件。
	var stale wireBlock
	call, stale = codingStep(t, s, cli, call, "edit", map[string]any{"path": "note", "sha256": hash, "old": "after", "new": "stale"}, nil)
	if !stale.IsError || !strings.Contains(stale.Content, "文件版本已变化") {
		t.Fatalf("stale edit escaped validation: %+v", stale)
	}
	step("command", map[string]any{"argv": []string{"sh", "-c", "git init -q && cat note >> order"}}, "exit=0")
	step("git_status", map[string]any{}, "note")
	step("git_diff", map[string]any{}, "exit=0")

	// 两条命令共享一次批量审批，核对每个回执及实际执行顺序。
	offset := len(call.request.results())
	body := wireStart
	for i, suffix := range []string{"B", "C"} {
		raw, err := json.Marshal(map[string][]string{"argv": {"sh", "-c", "printf " + suffix + " >> order"}})
		must(t, err)
		body += wireEvent("content_block_start", map[string]any{"index": i, "content_block": map[string]any{
			"type": "tool_use", "id": fmt.Sprintf("batch_%d", i), "name": "command", "input": map[string]any{},
		}}) + wireEvent("content_block_delta", map[string]any{"index": i, "delta": map[string]any{
			"type": "input_json_delta", "partial_json": string(raw),
		}}) + wireBlockEnd(i)
	}
	call.reply <- wireReply{prefix: body + wireFinish("tool_use")}
	call = s.wire.next("change file")
	results := call.request.results()
	if len(results) != offset+2 {
		t.Fatalf("expected two batch results, got %+v", results)
	}
	for i, result := range results[offset:] {
		if result.ToolUseID != fmt.Sprintf("batch_%d", i) || result.IsError || !strings.Contains(result.Content, "exit=0") {
			t.Fatalf("unexpected batch result: %+v", result)
		}
	}
	call.answer("file changed")
	cli.expect("[甲 · 已完成]", "file changed", "Bypass")
	cli.send("!printf D >> order\r")
	cli.expect("[甲 · 已完成]", "命令已完成。", "Bypass")
	cli.stop(false)
	s.wire.count("", 9)
	s.index("甲", 2, "")

	// 退出时仍处于免审批模式。恢复同一会话时应重新询问，也不能重放旧命令。
	reopened := s.startPair("", args)
	reopened.expect("[甲]", "命令已完成。", "手动审批")
	reopened.send("!printf D >> order\r")
	reopened.expect("Bash 命令", "printf D", "❯ 1. 是")
	reopened.send("3")
	reopened.expect("[甲 · 已完成]", "已拒绝命令。")
	reopened.stop(false)
	data, err := os.ReadFile(filepath.Join(s.workspace, "order"))
	must(t, err)
	if string(data) != "afterBCD" {
		t.Fatalf("unexpected effects or execution order: %q", data)
	}
}

func TestBypassShiftTabReturnsToManual(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	cli := s.startPair("", []string{"-model", "loopback-search", "-coding", "-workspace", s.workspace, "-state-dir", s.state, "--dangerously-skip-permissions"})
	cli.expect("[甲]", "    乙\r\n", "Bypass")
	// 启动参数只影响第一个会话。第二个会话需要独立授权。
	cli.send("\x1b\t")
	cli.expect("[乙]", "手动审批")
	cli.send("!printf x > denied\r")
	cli.expect("Bash 命令", "printf x", "❯ 1. 是")
	cli.send("3")
	cli.expect("[乙 · 已完成]", "已拒绝命令。")
	cli.send("\x1b\t")
	cli.expect("[甲]", "Bypass")
	cli.send("\x1b[Z")
	cli.expect("手动审批")
	cli.send("write\r")
	call := s.wire.next("write")
	next, result := codingStep(t, s, cli, call, "create", map[string]any{"path": "denied", "content": "no"}, func() {
		cli.expect("创建文件", "denied", "❯ 1. 是")
		cli.send("3")
	})
	if !result.IsError || !strings.Contains(result.Content, "approval_denied") {
		t.Fatalf("manual mode accepted a denied file creation: %+v", result)
	}
	next.answer("skipped")
	cli.expect("[甲 · 已完成]", "skipped", "手动审批")
	cli.stop(false)
	if _, err := os.Stat(filepath.Join(s.workspace, "denied")); !os.IsNotExist(err) {
		t.Fatal("denied file was created")
	}
}
