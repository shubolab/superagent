//go:build darwin || linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodingCommandPermissionScope(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	start := func(workspace string) *cliProcess {
		return s.startPair("", []string{"-model", "loopback-search", "-coding", "-state-dir", s.state, "-workspace", workspace})
	}
	cli := start(s.workspace)
	cli.ready()

	const script = "printf x >> counter"
	turn := func(prompt, command, choice string) {
		t.Helper()
		cli.send(prompt + "\r")
		call := s.wire.next(prompt)
		var decide func()
		if choice != "" {
			decide = func() {
				cli.expect("Bash 命令", "工作目录", command, "本会话允许完全相同的命令")
				cli.send(choice)
			}
		}
		args := map[string]any{"argv": []string{"/bin/sh", "-c", command}}
		next, result := codingStep(t, s, cli, call, "command", args, decide)
		want := "exit=0"
		if choice == "3" {
			want = "approval_denied"
		}
		if result.IsError != (choice == "3") || !strings.Contains(result.Content, want) {
			t.Fatalf("%s: got %+v, want %s", prompt, result, want)
		}
		next.answer(prompt + " done")
		cli.expect("已完成]", prompt+" done")
	}

	turn("remember", script, "2")
	turn("repeat", script, "")
	turn("changed", "printf y >> counter", "3")
	cli.send("\x1b\t")
	cli.expect("[乙]", "手动审批")
	turn("other session", script, "3")
	cli.send("\x1b\t")
	cli.expect("[甲 · 已完成]", "1 条已允许")
	turn("back", script, "")
	cli.stop(false)

	// 同一历史在不同项目中打开，不能沿用原终端的授权。
	other := filepath.Join(s.root, "other-project")
	must(t, os.Mkdir(other, 0700))
	cli = start(other)
	cli.expect("back done", "手动审批")
	turn("other workspace", script, "3")
	cli.stop(false)
	if _, err := os.Stat(filepath.Join(other, "counter")); !os.IsNotExist(err) {
		t.Fatalf("command escaped its workspace permission: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(s.workspace, "counter"))
	must(t, err)
	if string(data) != "xxx" {
		t.Fatalf("unexpected command effects: %q", data)
	}
}

func TestCodingPlanModeBlocksToolsAndLocalShell(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	cli := s.startPair("", []string{"-model", "loopback-search", "-coding", "-state-dir", s.state, "-workspace", s.workspace})
	cli.ready()
	const shiftTab = "\x1b[Z"
	const script = "printf x >> counter"
	command := map[string]any{"argv": []string{"/bin/sh", "-c", script}}
	cli.send(shiftTab)
	cli.expect("自动接受编辑")
	cli.send("edit\r")
	call := s.wire.next("edit")
	step := func(tool string, args map[string]any, decide func(), want string) {
		t.Helper()
		var result wireBlock
		call, result = codingStep(t, s, cli, call, tool, args, decide)
		if result.IsError != (want == "approval_denied") || !strings.Contains(result.Content, want) {
			t.Fatalf("%s: got %+v, want %s", tool, result, want)
		}
	}
	step("create", map[string]any{"path": "accepted", "content": "ok"}, nil, "写入")
	step("command", command, func() {
		cli.expect("Bash 命令", script, "本会话允许完全相同的命令")
		cli.send("2")
	}, "exit=0")
	call.answer("edit done")
	cli.expect("[甲 · 已完成]", "edit done", "1 条已允许")

	// 计划模式既要拦截模型提出的操作，也要拦截本地 ! 输入和先前记住的命令。
	cli.send(shiftTab)
	cli.expect("计划模式 · 只读")
	cli.send("plan\r")
	call = s.wire.next("plan")
	step("command", command, nil, "approval_denied")
	step("create", map[string]any{"path": "blocked", "content": "no"}, nil, "approval_denied")
	step("read", map[string]any{"path": "accepted"}, nil, "ok")
	call.answer("plan done")
	cli.expect("[甲 · 已完成]", "plan done")
	cli.send("!" + script + "\r")
	cli.expect("[甲 · 已完成]", "已拒绝命令。", "计划模式 · 只读")

	cli.send(shiftTab)
	cli.expect("手动审批")
	cli.send("!" + script + "\r")
	cli.expect("Bash 命令", script, "❯ 1. 是")
	cli.send("3")
	cli.expect("[甲 · 已完成]", "已拒绝命令。")
	cli.stop(false)
	s.wire.count("", 7)
	if _, err := os.Stat(filepath.Join(s.workspace, "blocked")); !os.IsNotExist(err) {
		t.Fatalf("plan mode allowed a file write: %v", err)
	}
	for name, want := range map[string]string{"accepted": "ok", "counter": "x"} {
		data, err := os.ReadFile(filepath.Join(s.workspace, name))
		must(t, err)
		if string(data) != want {
			t.Fatalf("%s: got %q, want %q", name, data, want)
		}
	}
}
