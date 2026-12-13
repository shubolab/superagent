package tui

import (
	"strings"
	"testing"
	"time"

	sdk "github.com/shubolab/superagent"
)

func TestActivityUsesLatestToolAndExcludesApprovalWait(t *testing.T) {
	start := time.Now()
	op := &operation{started: start}
	op.observe(sdk.Event{Seq: 1, Kind: sdk.EventTextDelta, TextDelta: "我会先复现", Step: 1})
	now := start.Add(3 * time.Second)
	if label := op.activity("运行中", 80, now); !strings.Contains(label, "正在回复") {
		t.Fatal(label)
	}
	cmd := sdk.ToolEvent{CallID: "c", Tool: "command", Target: "go test ./..."}
	op.observe(sdk.Event{Seq: 2, Kind: sdk.EventMessageCompleted, Step: 1, Message: &sdk.AssistantPreview{Text: "先复现", Calls: []sdk.ToolEvent{cmd}}})
	if label := op.activity("运行中", 80, now); !strings.Contains(label, "准备下一步") {
		t.Fatal(label)
	}
	op.observe(sdk.Event{Seq: 3, Kind: sdk.EventToolDispatched, Step: 1, Tool: &cmd})
	op.pausedAt = start.Add(-20 * time.Second)
	op.started = start.Add(-23 * time.Second)
	if op.elapsed(now) != 3*time.Second || op.activity("运行中", 80, now) != "等待审批…" {
		t.Fatal("charged for waiting on approval")
	}
	op.resumeClock()
	label := op.activity("运行中", 80, op.toolAt.Add(2*time.Second))
	if !strings.Contains(label, "Go 测试") || !strings.HasSuffix(label, "2s") {
		t.Fatal(label)
	}
	cmd.Status = sdk.ToolStatusFailed
	op.observe(sdk.Event{Seq: 4, Kind: sdk.EventToolCompleted, Step: 1, Tool: &cmd})
	if label = op.activity("运行中", 80, op.toolAt.Add(2*time.Second)); label != "等待模型响应… · 5s" {
		t.Fatal(label)
	}
	op.final = op.blocks()
	op.terminal = &sdk.Result{Outcome: sdk.Succeeded}
	if got := op.summary(op.toolAt.Add(2 * time.Second)); got != "已完成 · 5s · 1 次工具调用" {
		t.Fatal(got)
	}
}

func TestOneRunGitApproval(t *testing.T) {
	a := codingScreen()
	v := a.views[0]
	v.op = &operation{id: "run", input: "修复"}
	reply := make(chan bool, 1)
	first := Approval{RunID: "run", Tool: "command", Detail: "go test ./...", Workspace: "here", Reply: reply}
	a.requestApproval(first)
	if frame := a.frame(24, 80); !strings.Contains(frame, "[ ] Tab") || !strings.Contains(frame, "git diff 各一次") {
		t.Fatal(frame)
	}
	a.key(keyEvent{kind: completeCommand})
	if !strings.Contains(a.frame(24, 80), "[x] Tab") {
		t.Fatal("no explicit Git choice")
	}
	a.key(keyEvent{kind: insert, text: "2"})
	if len(reply) != 1 || !<-reply {
		t.Fatal("test command denied")
	}
	if v.op.takeGit("command", "here") || v.op.takeGit("git_diff", "elsewhere") {
		t.Fatal("Git approval crossed a boundary")
	}
	batch := Approval{RunID: "run", Workspace: "here", Tool: "command", Commands: []string{"go test ./...", "diff", "status"}, CommandTools: []sdk.ToolRef{"command", "git_diff", "git_status"}, Selected: []bool{true, true, true}, Reply: reply}
	a.requestApproval(batch)
	if len(reply) != 1 || !<-reply || a.pendingApproval() != nil {
		t.Fatal("authorized checks asked twice")
	}
	a.requestApproval(batch)
	if p := a.pendingApproval(); p == nil || len(p.Commands) != 2 || p.Commands[0] != "diff" || p.Commands[1] != "status" {
		t.Fatal("one-shot Git approval reused")
	}
	a.key(keyEvent{kind: cancelRun})
	if len(reply) != 1 || <-reply {
		t.Fatal("did not reject batch")
	}
}

func TestGitApprovalCannotBeGrantedImplicitly(t *testing.T) {
	for _, tc := range []string{"default", "deny", "shrink", "paste", "plan", "next-run", "other-session"} {
		t.Run(tc, func(t *testing.T) {
			a := codingScreen()
			v := a.views[0]
			v.op = &operation{id: "run"}
			reply := make(chan bool, 1)
			p := Approval{RunID: "run", Tool: "edit", Detail: "totals.go", Workspace: "here", Reply: reply}
			a.requestApproval(p)
			a.frame(24, 80)
			if tc != "default" {
				a.key(keyEvent{kind: completeCommand, pasted: tc == "paste"})
			}
			if tc == "shrink" {
				a.frame(24, 42)
			} else {
				a.frame(24, 80)
			}
			if tc == "deny" {
				a.key(keyEvent{kind: cancelRun})
			} else {
				a.key(keyEvent{kind: submit})
			}
			if len(reply) != 1 || <-reply != (tc != "deny") {
				t.Fatal("wrong edit choice")
			}
			switch tc {
			case "plan":
				a.cycleMode()
				a.cycleMode()
				a.cycleMode()
			case "next-run":
				v.op = &operation{id: "next"}
			case "other-session":
				v = &view{op: &operation{id: "other"}}
				a.views = append(a.views, v)
			}
			if v.op.takeGit("git_diff", "here") || v.op.takeGit("git_status", "here") {
				t.Fatal("unexpected Git permission")
			}
		})
	}
}

func TestProgressOnlyRedrawsChangedRow(t *testing.T) {
	old := beginFrame + "top\r\n\x1b[2K计时 1s\r\n输入" + endFrame
	next := strings.Replace(old, "1s", "2s", 1)
	got := tickFrame(old, next)
	if got != "\x1b[?2026h\x1b7\x1b[2;1H\x1b[2K计时 2s\x1b8"+endFrame {
		t.Fatalf("%q", got)
	}
	for _, full := range []string{next + "x", strings.Replace(next, "top", "", 1), strings.Replace(next, "top", "top\r\nmore", 1)} {
		if tickFrame(old, full) != full {
			t.Fatal("incomplete repaint")
		}
	}
}

func TestGroupedExplorationPreservesOrderAndFailures(t *testing.T) {
	blocks := []block{
		{kind: toolBlock, tool: "list", text: "."}, {kind: toolBlock, tool: "grep", text: "Total"},
		{kind: toolBlock, tool: "read", text: "totals.go"}, {kind: toolBlock, tool: "read", status: "已失败", text: "bad.go"},
		{kind: toolBlock, tool: "read", status: "执行中…", text: "test.go"}}
	summary := transcriptText(appendRows(nil, blocks, 80, false))
	for _, want := range []string{"列目录 1 次 · 搜索 1 次 · 读取 1 次", ". · Total · totals.go", "Read(bad.go)", "已失败", "执行中…"} {
		if !strings.Contains(summary, want) {
			t.Fatal(summary)
		}
	}
	if detail := transcriptText(appendRows(nil, blocks, 80, true)); strings.Count(detail, "⏺ ") != 5 || !strings.Contains(detail, "Grep(Total)") {
		t.Fatal(detail)
	}
}

func TestRejectedEditIsNotAWrite(t *testing.T) {
	b := toolEventBlock(sdk.ToolEvent{Tool: "edit", Status: sdk.ToolStatusRejected, Code: "invalid_arguments"}, false)
	got := transcriptText(appendRows(nil, []block{b}, 80, false))
	if strings.Contains(got, "Update()") || !strings.Contains(got, "编辑参数无效，本次未写入文件") {
		t.Fatal(got)
	}
}
