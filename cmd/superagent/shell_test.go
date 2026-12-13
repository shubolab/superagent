//go:build darwin || linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	sdk "github.com/shubolab/superagent"
)

func TestShellCommand(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	args := []string{"-model", "loopback-search", "-coding", "-state-dir", s.state, "-workspace", s.workspace}
	cli := s.startPair("", args)
	cli.ready()
	marker := filepath.Join(s.workspace, "marker")
	cli.send("!printf 'local-%s' shell && printf x >> marker\r")
	cli.expect("Bash 命令", "❯ 1. 是", "/bin/sh", "printf")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("command ran before approval")
	}
	cli.send("\r")
	cli.expect("[甲 · 已完成]", "local-shell", "命令已完成。")
	cli.send("!printf y >> marker\r")
	cli.expect("Bash 命令", "❯ 1. 是", "printf y")
	cli.send("\x1b")
	cli.expect("[甲 · 已完成]", "已拒绝命令。")
	cli.stop(false)

	idx := s.index("甲", 2, "")
	id := idx.Receipts[0].RunID
	record := s.terminalCheckpoint(id)
	verifyRun(t, record, id, sdk.Succeeded, 2)
	messages := record.Result.Messages
	if len(messages) != 4 || messages[2].Tool == nil || messages[2].Tool.Tool != "command" {
		t.Fatalf("missing tool result: %+v", messages)
	}
	result := messages[2].Tool.Result
	if result.Completion == nil || !strings.HasSuffix(result.Completion.Content, "\nlocal-shell") ||
		len(result.Completion.Artifacts) != 1 || result.Usage == nil || result.Usage.RawOutputBytes == nil ||
		*result.Usage.RawOutputBytes != uint64(len("local-shell")) {
		t.Fatalf("missing metered output: %+v", result)
	}
	reopened := s.startPair("", args)
	reopened.expect("[甲]", "local-shell", "已拒绝命令。")
	reopened.stop(false)
	data, err := os.ReadFile(marker)
	must(t, err)
	if string(data) != "x" {
		t.Fatalf("unexpected effects after denial or reopen: %q", data)
	}
	s.wire.count("", 0)
}

func TestShellProvider(t *testing.T) {
	provider := shellCommand{}
	generate := func(req sdk.ModelRequest) *sdk.ModelReply {
		t.Helper()
		stream, err := provider.Generate(t.Context(), req)
		must(t, err)
		defer stream.Close()
		event, err := stream.Recv()
		must(t, err)
		if event.Kind != sdk.ModelCompleted || event.Reply == nil {
			t.Fatal(event)
		}
		if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
			t.Fatal("more than one completion")
		}
		return event.Reply
	}
	reject := func(req sdk.ModelRequest) {
		t.Helper()
		if stream, err := provider.Generate(t.Context(), req); stream != nil || !errors.Is(err, sdk.ErrInvalidRequest) {
			t.Fatalf("accepted malformed shell request: %+v, %v", req, err)
		}
	}
	const input = "!  printf '%s' \"界\" > note\ncat note  "
	req := sdk.ModelRequest{
		Model: "terminal-shell", RunID: "local", Step: 1, Instruction: input,
		Tools: []sdk.ModelTool{{Ref: "command"}},
		Messages: []sdk.Message{
			{User: &sdk.UserMessage{Text: "!old"}},
			{Assistant: &sdk.AssistantMessage{Text: "old"}},
			{User: &sdk.UserMessage{Text: input}},
		},
	}
	first := generate(req)
	if first.Finish != sdk.ModelFinishToolCalls || len(first.ToolCalls) != 1 || first.ToolCalls[0].Tool != "command" {
		t.Fatal(first)
	}
	call := first.ToolCalls[0]
	var args struct{ Argv []string }
	must(t, json.Unmarshal(call.Arguments, &args))
	if !slices.Equal(args.Argv, []string{"/bin/sh", "-c", input[1:]}) {
		t.Fatalf("modified shell input: %q", args.Argv)
	}
	for _, text := range []string{"", "!", "!   ", "!bad\x00", "printf hi", " !printf hi"} {
		bad := req
		bad.Instruction, bad.Messages = text, []sdk.Message{{User: &sdk.UserMessage{Text: text}}}
		reject(bad)
	}
	bad := req
	bad.Messages = append(slices.Clone(req.Messages), sdk.Message{User: &sdk.UserMessage{Text: "!other"}})
	reject(bad)
	bad = req
	bad.Tools = nil
	reject(bad)
	bad = req
	bad.Model = "chat"
	reject(bad)
	req.Step = 2
	reject(req)
	result := sdk.ToolResult{RunID: req.RunID, CallID: call.CallID, State: sdk.ToolExecutionKnown,
		Completion: &sdk.ToolCompletion{Outcome: sdk.ToolFailed}, Reason: &sdk.ToolReason{Code: "operation_failed"}}
	req.Messages = append(req.Messages,
		sdk.Message{Assistant: &sdk.AssistantMessage{ToolCalls: first.ToolCalls}},
		sdk.Message{Tool: &sdk.ToolMessage{Tool: "command", Result: result}})
	if answer := generate(req); answer.Finish != sdk.ModelFinishStop || len(answer.ToolCalls) != 0 || !strings.Contains(answer.Text, "失败") {
		t.Fatal(answer)
	}
	bad = req
	bad.Messages = append(slices.Clone(req.Messages), sdk.Message{User: &sdk.UserMessage{Text: input}})
	reject(bad)
	bad.Step = 1
	reject(bad)
	bad = req
	bad.Step = 3
	reject(bad)
	req.Messages[len(req.Messages)-1].Tool.Result.RunID = "previous"
	reject(req)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := provider.Generate(ctx, req); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestShellAndChatStaySeparate(t *testing.T) {
	s := newSearchCase(t, os.Args[0])
	cli := s.startPair("", []string{"-model", "loopback-search", "-coding", "-state-dir", s.state, "-workspace", s.workspace})
	cli.ready()
	// 普通问题中的 ! 不是命令。在普通模型请求期间按 Ctrl+X Ctrl+S 也不能把命令追加给模型。
	cli.send("explain !printf\r")
	chat := s.wire.next("explain !printf")
	cli.send("!printf 'shell-%s' result\x18\x13")
	cli.expect("待发送 1/1", "!printf")
	chat.answer("!printf unsafe > unexpected")
	cli.expect("Bash 命令", "❯ 1. 是", "shell-%s")
	cli.send("\r")
	cli.expect("[甲 · 已完成]", "shell-result", "命令已完成。")
	s.wire.count("", 1)

	// 回到普通对话时，只能带入已确认的命令历史，不得把旧命令重新当成待执行输入。
	cli.send("show result\r")
	next := s.wire.next("show result")
	if results := next.request.results(); len(results) != 1 || !strings.Contains(results[0].Content, "shell-result") {
		t.Fatalf("unexpected shell history: %+v", results)
	}
	next.answer("shown")
	cli.expect("[甲 · 已完成]", "shown")
	cli.stop(false)
	s.wire.count("", 2)
	s.index("甲", 3, "")
	if _, err := os.Stat(filepath.Join(s.workspace, "unexpected")); !os.IsNotExist(err) {
		t.Fatal("assistant text was treated as a shell command")
	}
}
