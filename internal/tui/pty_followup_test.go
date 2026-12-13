//go:build darwin || linux

package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	sdk "github.com/shubolab/superagent"
)

func TestPTYFollowupsAndDraft(t *testing.T) {
	r := newRig(t, 2, 2, time.Second)
	gate := make(chan struct{})
	commit := r.app.services.commit
	r.app.services.commit = func(s *sdk.Session, ctx context.Context, id sdk.RunID) (sdk.SessionCommit, error) {
		if !pause(ctx, gate) {
			return sdk.SessionCommit{}, ctx.Err()
		}
		return commit(s, ctx, id)
	}
	r.launch()
	r.holdA()
	r.send("follow\rdiscard\r")
	r.expect("待发送 2/2 · discard", "↑ 取回编辑")
	r.send("\x1b[A\x15")
	r.expect("待发送 1/1 · follow")
	r.send("\x1b[A")
	r.expect("❯ follow")
	r.send("-edited\rthird\rnext draft")
	r.expect("待发送 1/2 · follow-edited", "待发送 2/2 · third", "❯ next draft")
	r.send("\x1b\tother draft")
	if frame := r.expect("[乙]", "❯ other draft"); strings.Contains(frame, "follow-edited") {
		t.Fatal("A's queue leaked into B")
	}
	r.finishA()
	r.expect("甲 · 保存中", "❯ other draft")
	r.noDispatch()
	close(gate)
	second := r.called("follow-edited", 1)
	if messages := second.request.Messages; len(messages) != 5 || messages[3].Assistant.Text != "a-done" {
		t.Fatalf("follow-up did not use committed history: %+v", messages)
	}
	r.send("\x1b\t")
	r.expect("[甲 · 运行中]", "待发送 1/1 · third", "❯ next draft")
	second.complete("second-answer")
	r.called("third", 1).complete("third-answer")
	r.expect("[甲 · 已完成]", "third-answer", "❯ next draft")
	r.noDispatch()
	r.saved(0, 3)
	r.saved(1, 0)
}

func TestPTYCancelPausesFollowups(t *testing.T) {
	r := newRig(t, 1, 1, time.Second)
	r.launch()
	r.send("original\r")
	r.called("original", 1)
	r.expect("[甲 · 运行中]", "Esc 取消")
	r.send("queued\r\x1b")
	r.expect("[甲 · 已取消]", "已暂停 1/1 · queued", "Enter 继续队列")
	r.send("added after cancel\r")
	r.expect("已暂停 2/2 · added after cancel")
	r.noDispatch()
	r.send("\x1b[A\x15")
	r.expect("已暂停 1/1 · queued")
	r.send("\r")
	r.called("queued", 1).complete("resumed")
	r.expect("[甲 · 已完成]", "⏺ resumed")
	r.saved(0, 2)
}

func TestPTYSteerCurrentRun(t *testing.T) {
	r := newRig(t, 1, 1, time.Second)
	r.launch()
	r.send("first\r")
	first := r.called("first", 1)
	r.expect("[甲 · 运行中]", "Ctrl+Enter 补充本轮")
	r.send("read only\x18\x13")
	r.expect("本轮已接收补充要求")
	first.tool()
	next := r.called("read only", 2)
	if next.request.RunID != first.request.RunID {
		t.Fatal("steering started a new Run")
	}
	next.complete("updated")
	frame := r.expect("[甲 · 已完成]", "❯ read only", "⏺ updated")
	if strings.Count(frame, "read only") != 1 {
		t.Fatal("duplicated steering after commit")
	}
	r.saved(0, 1)
	r.noDispatch()
}

func TestPTYSteerRejectedKeepsDraft(t *testing.T) {
	r := newRig(t, 1, 1, time.Second)
	running, release := make(chan struct{}), make(chan struct{})
	wait := r.app.services.wait
	r.app.services.wait = func(run *sdk.Run, ctx context.Context) (sdk.Result, error) {
		res, err := wait(run, ctx)
		close(running)
		pause(ctx, release)
		return res, err
	}
	r.launch()
	r.send("task\r")
	r.called("task", 1).complete("finished")
	recv(t, r.ctx, running)
	r.send("late\x18\x13")
	r.expect("未能补充本轮，已保留草稿", "❯ late")
	close(release)
	r.expect("[甲 · 已完成]", "❯ late")
	r.noDispatch()
}

func TestPTYHistoryPages(t *testing.T) {
	r := newRig(t, 1, 1, time.Second)
	s := r.sessions[0]
	for i := 1; i <= 10; i++ {
		input := fmt.Sprintf("turn-%02d", i)
		run, err := s.Start(r.ctx, sdk.StartRequest{ID: s.NewRunID(), Model: "model", Input: sdk.UserMessage{Text: input}})
		if err != nil {
			t.Fatal(err)
		}
		r.called(input, 1).complete(fmt.Sprintf("answer-%02d", i))
		if _, err := run.Wait(r.ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CommitRun(r.ctx, run.ID()); err != nil {
			t.Fatal(err)
		}
	}
	r.launch()
	r.send("draft")
	if first := r.expect("answer-10", "❯ draft", "PgUp 查看更早对话"); strings.Contains(first, "answer-01") {
		t.Fatal("loaded more than one page at startup")
	}
	r.send("\x1b[5~")
	older := r.expect("answer-01", "answer-02", "answer-03", "❯ draft")
	if strings.Count(older, "answer-03") != 1 || strings.Index(older, "answer-02") > strings.Index(older, "answer-03") {
		t.Fatal("duplicate or reordered history")
	}
	r.send("\x1b[1;5F")
	r.expect("answer-10", "❯ draft")
	r.noDispatch()
}

func TestPTYLongAnswerAndToolDetails(t *testing.T) {
	r := newRig(t, 1, 1, time.Second)
	r.launch()
	r.holdA()
	r.finishA()
	if frame := r.expect("[甲 · 已完成]", "slow()"); strings.Contains(frame, "released") {
		t.Fatal("tool content exposed in summary")
	}
	r.send("\x0f")
	r.expect("参数 · {}", "结果 · released")
	r.send("\x1b\t")
	if frame := r.expect("[乙]"); strings.Contains(frame, "released") {
		t.Fatal("tool details leaked into other session")
	}
	r.send("\x1b\t")
	r.expect("结果 · released")
	r.send("\x0f")
	if frame := r.expect("slow()", "? 快捷键"); strings.Contains(frame, "released") {
		t.Fatal("tool content did not collapse")
	}
	r.send("long\r")
	call := r.called("long", 1)
	call.complete("start-long\n" + strings.Repeat("0123456789-abcdefghij\n", 800) + "end-long")
	r.expect("[甲 · 已完成]", "end-long")
	r.send(strings.Repeat("\x1b[5~", 36))
	r.expect("start-long", "历史")
	r.send("\x1b[1;5F")
	r.expect("end-long")
}

func TestPTYReopenBeyondHistoryWindow(t *testing.T) {
	r := newRig(t, 1, 1, time.Second)
	session := r.sessions[0]
	run, err := session.Start(r.ctx, sdk.StartRequest{ID: session.NewRunID(), Model: "model", Input: sdk.UserMessage{Text: "big"}})
	if err != nil {
		t.Fatal(err)
	}
	r.called("big", 1).complete(strings.Repeat("0123456789", 1700) + "\nlarge-confirmed")
	if _, err := run.Wait(r.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := session.CommitRun(r.ctx, run.ID()); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Snapshot(r.ctx); err != sdk.ErrSessionHistoryLimit {
		t.Fatalf("expected limited model window, got %v", err)
	}
	r.launch()
	r.send("draft")
	r.expect("large-confirmed", "❯ draft")
	r.noDispatch()
}

func TestPTYReconnectRetainedEvents(t *testing.T) {
	for _, tc := range []struct {
		name string
		gap  bool
	}{{"overlap", false}, {"evicted", true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, 1, 1, time.Second)
			observe := r.app.services.observe
			r.app.services.observe = func(run *sdk.Run, ctx context.Context) (sdk.EventStream, error) {
				stream, err := observe(run, ctx)
				if err == nil && r.audit.count("observe", run.ID()) == 1 {
					return &interruptAfterEvent{EventStream: stream, kind: sdk.EventTextDelta}, nil
				}
				return stream, err
			}
			r.launch()
			r.send("watch\r")
			call := r.called("watch", 1)
			id := call.request.RunID
			call.text("head")
			r.expect("⏺ head", "观察中断，等待结果", "Ctrl+L 重连")
			if tc.gap {
				// Wait until the runner actually evicts this oversized event.
				probe, err := r.app.cfg.Client.Run(id).Observe(r.ctx)
				if err != nil {
					t.Fatal(err)
				}
				call.text(strings.Repeat("x", 17<<10))
				for err == nil {
					_, err = probe.Recv()
				}
				probe.Close()
				if err != sdk.ErrObserveOverflow {
					t.Fatalf("expected eviction, got %v", err)
				}
			}
			call.text("-tail")
			r.send("\x0c\x0c")
			if tc.gap {
				frame := r.expect("观察缺口", "缺少 1 条事件", "⏺ -tail")
				if strings.Contains(frame, "head-tail") {
					t.Fatal("joined across missing delta")
				}
			} else {
				r.expect("⏺ head-tail")
			}
			call.text("-live")
			r.expect("-tail-live")
			call.complete("confirmed")
			frame := r.expect("[甲 · 已完成]", "⏺ confirmed")
			if strings.Contains(frame, "观察缺口") || strings.Contains(frame, "tail-live") {
				t.Fatal("stale previews")
			}
			if r.audit.count("observe", id) != 2 || r.audit.count("commit", id) != 1 || r.audit.count("start", id) != 1 {
				t.Fatal("reconnect repeated a lifecycle operation")
			}
			r.saved(0, 1)
		})
	}
}

func TestPTYSlashCommandsAndPaths(t *testing.T) {
	r := newRig(t, 1, 1, time.Second)
	r.launch()
	r.send("/")
	if frame := r.expect("/clear", "/resume", "/help", "/new"); strings.Contains(frame, "/output") {
		t.Fatal("suggested missing output")
	}
	r.send("help\r")
	r.expect("Ctrl+G", "Ctrl+L", "Esc  返回")
	r.send("\x1b/tools\r")
	r.expect("Ctrl+O 返回")
	r.noDispatch()
	r.send("/tools/file\r")
	r.called("/tools/file", 1).complete("path")
	r.expect("[甲 · 已完成]", "⏺ path")
	r.send("/help\n\r")
	r.called("/help\n", 1).complete("multiline")
	r.expect("[甲 · 已完成]", "⏺ multiline")
}
