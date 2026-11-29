//go:build darwin || linux

package main

import (
	"path/filepath"
	"testing"

	files "github.com/shubolab/superagent/internal/session"
)

func commandSessionNavigation(t *testing.T, binary string) {
	s := newSearchCase(t, binary)
	args := []string{"-model", "loopback-search", "-state-dir", s.state, "-parallel", "2"}
	app := s.startArgs("", args)
	ready := app.expect("新对话\r\n", "输入消息…", "Ctrl+N 新对话", "Ctrl+S 历史")
	for _, legacy := range []string{"甲", "乙", "对话 2", "空闲"} {
		rejectFrame(t, ready, legacy)
	}
	app.send("/sessions\r")
	app.expect("历史对话", "暂无历史对话")
	app.send("\x1b")
	app.expect("新对话\r\n", "Enter 发送")
	assertSavedSessions(t, s.state, 0)
	s.wire.count("", 0)

	app.send("alpha topic\r")
	alpha := s.wire.next("alpha topic")
	app.expect("alpha topic · 运行中")
	app.send("\x13")
	app.expect("历史对话", "› alpha topic", "运行中")
	app.send("\x1b")
	app.expect("alpha topic · 运行中")
	app.send("\x0e")
	blank := app.expect("新对话\r\n", "Enter 发送")
	rejectFrame(t, blank, "alpha topic")
	app.send("beta topic\r")
	beta := s.wire.next("beta topic")
	checkHistory(t, beta.request, "beta topic")
	alpha.answer("alpha-answer")
	beta.answer("beta-answer")
	app.expect("beta topic · 已完成", "助手 · beta-answer")
	selectConversation(app, "alpha", "alpha topic")
	frame := app.expect("alpha topic · 已完成", "助手 · alpha-answer")
	rejectFrame(t, frame, "beta-answer")
	app.send("alpha-draft")
	selectConversation(app, "beta", "beta topic")
	frame = app.expect("beta topic · 已完成", "助手 · beta-answer")
	rejectFrame(t, frame, "alpha-draft")
	selectConversation(app, "alpha", "alpha topic")
	app.expect("助手 · alpha-answer", "> alpha-draft")
	app.stop(false)
	assertSavedSessions(t, s.state, 2)

	legacy := s.startArgs("", append(append([]string(nil), args...), "-session", "甲"))
	legacy.expect("甲\r\n", "输入消息…")
	legacy.send("old topic\r")
	s.wire.next("old topic").answer("old-answer")
	legacy.expect("甲 · 已完成", "助手 · old-answer")
	prior := s.index("甲", 1, "").Receipts[0]
	legacy.stop(false)

	reopened := s.startArgs("", args)
	frame = reopened.expect("新对话\r\n", "输入消息…")
	rejectFrame(t, frame, "alpha-answer")
	selectConversation(reopened, "甲", "old topic")
	frame = reopened.expect("old topic\r\n", "助手 · old-answer", "Enter 发送")
	rejectFrame(t, frame, "beta-answer")
	reopened.send("old follow-up\r")
	followup := s.wire.next("old follow-up")
	checkHistory(t, followup.request, "old topic", "old-answer", "old follow-up")
	followup.answer("followup-answer")
	reopened.expect("助手 · followup-answer", "old topic · 已完成")
	if got := s.index("甲", 2, "").Receipts[0]; got != prior {
		t.Fatal("history navigation replaced the original receipt")
	}
	reopened.send("/new\r")
	reopened.expect("新对话\r\n", "输入消息…")
	reopened.stop(false)
	assertSavedSessions(t, s.state, 3)
	s.wire.count("", 4)

	inFlight := s.startArgs("", args)
	inFlight.expect("新对话\r\n", "输入消息…")
	inFlight.send("pending topic\r")
	s.wire.next("pending topic")
	inFlight.expect("pending topic · 运行中")
	store := files.Files{Directory: filepath.Join(s.state, "sessions")}
	list, err := store.List(t.Context(), terminalSubject, localRunner)
	must(t, err)
	var pendingSession string
	for _, item := range list {
		if item.Prompt == "pending topic" {
			pendingSession = item.Session
			break
		}
	}
	if pendingSession == "" {
		t.Fatal("the selector did not discover the original pending session")
	}
	idx, err := s.store(pendingSession).Load()
	must(t, err)
	if idx.Pending == nil {
		t.Fatal("missing original pending run")
	}
	inFlight.stop(true)
	recovery := s.startArgs("", args)
	recovery.expect("新对话\r\n", "输入消息…")
	selectConversation(recovery, "pending", "pending topic")
	recovery.expect("pending topic · 可继续", "RunID "+string(idx.Pending.Request.ID), "Enter 继续原 Run")
	recovery.stop(false)
	s.wire.count("pending topic", 1)
}

func selectConversation(app *cliProcess, query, title string) {
	app.t.Helper()
	app.send("\x13" + query)
	app.expect("历史对话", "> "+query, "› "+title)
	app.send("\r")
}

func assertSavedSessions(t *testing.T, state string, want int) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(state, "sessions", "*.session"))
	if err != nil || len(paths) != want {
		t.Fatalf("session indexes = %d, want %d (%v)", len(paths), want, err)
	}
}
