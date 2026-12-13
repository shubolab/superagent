//go:build darwin || linux

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	sdk "github.com/shubolab/superagent"
)

func requestCodingTool(t *testing.T, call *wireCall, tool string, args map[string]any) string {
	t.Helper()
	id := fmt.Sprintf("use_%d", len(call.request.results()))
	raw, err := json.Marshal(args)
	must(t, err)
	body := wireEvent("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "tool_use", "id": id, "name": tool, "input": map[string]any{}}}) +
		wireEvent("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(raw)}}) + wireBlockEnd(0)
	call.reply <- wireReply{prefix: wireStart + body + wireFinish("tool_use")}
	return id
}

func codingStep(t *testing.T, s *searchCase, p *cliProcess, call *wireCall, tool string, args map[string]any, decide func()) (*wireCall, wireBlock) {
	t.Helper()
	id := requestCodingTool(t, call, tool, args)
	if decide != nil {
		decide()
	}
	var next *wireCall
	select {
	case next = <-s.wire.calls:
		if next.request.lastUser() != call.request.lastUser() {
			t.Fatalf("unexpected user after %s", tool)
		}
	case <-p.drained:
		p.failExpectation("unexpected exit after", []string{tool})
	case <-p.ctx.Done():
		p.failExpectation("missing response after", []string{tool})
	}
	results := next.request.results()
	if len(results) == 0 || results[len(results)-1].ToolUseID != id {
		t.Fatalf("missing %s result: %+v", tool, results)
	}
	return next, results[len(results)-1]
}

func TestCodingGoRepair(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	s.file("go.mod", "module example.org/repair\n\ngo 1.24\n")
	s.file("calc.go", "package repair\n\nfunc add(x, y int) int { return x - y }\n")
	s.file("caller.go", "package repair\n\nfunc Total(x, y int) int { return add(x, y) }\n")
	for _, args := range [][]string{{"init", "-q"}, {"add", "calc.go", "caller.go"}} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = s.workspace
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git fixture: %s %v", out, err)
		}
	}
	cli := s.startPair("", []string{"-model", "loopback-search", "-coding", "-state-dir", s.state, "-workspace", s.workspace})
	cli.ready()
	cli.send("fix sum\r")
	call := s.wire.next("fix sum")
	if len(call.request.Tools) != 11 {
		t.Fatalf("unexpected tools %+v", call.request.Tools)
	}
	step := func(tool string, args map[string]any, confirm string, failed bool, want string) string {
		t.Helper()
		var decide func()
		if confirm != "" {
			decide = func() {
				cli.expect("❯ 1. 是", "3. 否", confirm)
				cli.send("\r")
			}
		}
		var result wireBlock
		call, result = codingStep(t, s, cli, call, tool, args, decide)
		if result.IsError != failed || !strings.Contains(result.Content, want) {
			t.Fatalf("%s: %+v, want %q", tool, result, want)
		}
		return result.Content
	}
	step("list", map[string]any{"path": "."}, "", false, "calc.go")
	step("glob", map[string]any{"path": ".", "pattern": "*.go"}, "", false, "caller.go")
	step("grep", map[string]any{"path": ".", "pattern": "add("}, "", false, "calc.go:3:")
	hash := func(name string) string {
		t.Helper()
		text := step("read", map[string]any{"path": name, "start": 3}, "", false, "3 | func")
		return strings.TrimPrefix(strings.Fields(text)[0], "sha256=")
	}
	first, second := hash("calc.go"), hash("caller.go")
	test := "package repair\nimport \"testing\"\nfunc TestTotal(t *testing.T) { if Total(2, 1) != 3 { t.Fatal(\"wrong sum\") } }\n"
	step("create", map[string]any{"path": "calc_test.go", "content": test}, "calc_test.go", false, "写入")
	command := map[string]any{"argv": []string{filepath.Join(runtime.GOROOT(), "bin", "go"), "test", "."}}
	step("command", command, "无沙箱", true, "wrong sum")
	step("patch", map[string]any{"path": "calc.go", "sha256": first, "edits": []map[string]string{{"old": "add(", "new": "sum("}, {"old": "x - y", "new": "x + y"}}}, "x + y", false, "写入")
	step("edit", map[string]any{"path": "caller.go", "sha256": second, "old": "add(", "new": "sum("}, "caller.go", false, "写入")
	step("command", command, "无沙箱", false, "exit=0")
	step("git_status", map[string]any{}, "status", false, "calc_test.go")
	step("git_diff", map[string]any{"path": "calc.go"}, "diff", false, "x + y")
	call.answer("fixed and verified")
	cli.expect("[甲 · 已完成]", "fixed and verified")
	cli.stop(false)
	s.index("甲", 1, "")
}

func TestCodingDenialAndStaleEdit(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	cli := s.startPair("", []string{"-model", "loopback-search", "-coding", "-state-dir", s.state, "-workspace", s.workspace})
	cli.ready()
	cli.send("check\r")
	call := s.wire.next("check")
	step := func(tool string, args map[string]any, decide func(), want string) {
		t.Helper()
		var result wireBlock
		call, result = codingStep(t, s, cli, call, tool, args, decide)
		if !result.IsError || !strings.Contains(result.Content, want) {
			t.Fatalf("%s: %+v", tool, result)
		}
	}
	step("create", map[string]any{"path": "blocked", "content": "no"}, func() {
		cli.expect("创建文件", "❯ 1. 是", "blocked")
		cli.send("\x1b[200~1\x1b[201~3")
	}, "approval_denied")
	step("command", map[string]any{"argv": []string{"touch", "blocked"}}, func() {
		cli.expect("Bash 命令", "❯ 1. 是", "touch", "blocked")
		cli.send("\x1b")
	}, "approval_denied")
	if _, err := os.Stat(filepath.Join(s.workspace, "blocked")); !os.IsNotExist(err) {
		t.Fatal("denial did not prevent side effects")
	}
	step("read", map[string]any{"path": "../blocked"}, nil, "invalid_arguments")
	step("read", map[string]any{"path": ".git/config"}, nil, "invalid_arguments")
	must(t, os.Symlink(s.state, filepath.Join(s.workspace, "other")))
	step("list", map[string]any{"path": "other"}, nil, "operation_failed")
	var read wireBlock
	call, read = codingStep(t, s, cli, call, "read", map[string]any{"path": "docs/health.txt"}, nil)
	hash := strings.TrimPrefix(strings.Fields(read.Content)[0], "sha256=")
	step("edit", map[string]any{"path": "docs/health.txt", "sha256": hash, "old": "ready", "new": "ok"}, func() {
		cli.expect("编辑文件", "❯ 1. 是", "health.txt")
		s.file("docs/health.txt", "user changed it")
		cli.send("\r")
	}, "文件版本已变化")
	data, err := os.ReadFile(filepath.Join(s.workspace, "docs/health.txt"))
	must(t, err)
	if string(data) != "user changed it" {
		t.Fatal("lost external edit")
	}
	call.answer("no changes")
	cli.expect("[甲 · 已完成]", "no changes")
	cli.stop(false)
}

// 进程在命令回执已确认、下一个模型请求还在途时退出。重新接管不会重发这两项操作。
func TestCodingRestartKeepsOutput(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	s.file("report.txt", strings.Repeat("first page\n", 3300)+"last line after restart\n")
	args := []string{"-model", "loopback-search", "-coding", "-state-dir", s.state, "-workspace", s.workspace}
	p := s.startPair("", args)
	p.ready()
	p.send("restart\r")
	call := s.wire.next("restart")
	_, result := codingStep(t, s, p, call, "command", map[string]any{"argv": []string{"sh", "-c", "echo once >> counter && cat report.txt"}}, func() {
		p.expect("Bash 命令", "❯ 1. 是", "counter")
		p.send("\r")
	})
	if result.IsError || !strings.Contains(result.Content, "完整捕获内容") || strings.Contains(result.Content, "last line after restart") {
		t.Fatalf("unexpected command preview: %q", result.Content[:min(300, len(result.Content))])
	}
	idx, err := s.store("甲").Load()
	must(t, err)
	id := idx.Pending.Request.ID
	p.stop(true)
	var frozen struct{ Owner struct{ Expires time.Time } }
	raw, err := os.ReadFile(s.checkpointPath(id))
	must(t, err)
	must(t, json.Unmarshal(raw, &frozen))
	time.Sleep(time.Until(frozen.Owner.Expires))
	next := s.startPair("", args)
	next.expect("[甲 · 可继续]")
	next.send("\r")
	next.expect("模型请求已中断")
	next.send("/output\r")
	next.expect("完整输出", "first page", "Esc 返回")
	next.send("\x1b[1;5F")
	next.expect("完整输出", "last line after restart")
	next.send("\x1b")
	next.expect("模型请求已中断", "first page")
	next.stop(false)
	s.index("甲", 1, "")
	record := s.checkpoint(id)
	if record.Result == nil || record.Result.Stop == nil || record.Result.Stop.Code != sdk.StopModelInterrupted {
		t.Fatalf("missing interrupted result %+v", record.Result)
	}
	data, err := os.ReadFile(filepath.Join(s.workspace, "counter"))
	must(t, err)
	if string(data) != "once\n" {
		t.Fatalf("repeat command: %q", data)
	}
	s.wire.count("restart", 2)
}
