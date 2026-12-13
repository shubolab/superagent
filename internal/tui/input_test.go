package tui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/shubolab/superagent"
)

func feedInput(t *testing.T, a *app, text string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	for key := range readKeys(ctx, strings.NewReader(text)) {
		if key.resume != nil {
			close(key.resume)
			t.Fatal("unexpected editor request")
		}
		a.key(key)
	}
	if err := ctx.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestInputExitAndInterrupt(t *testing.T) {
	v := &view{ready: true}
	a := &app{views: []*view{v}}
	feedInput(t, a, "a👩‍💻b\x1b[D\x1b[D\x04")
	if a.exitRequested || v.draft.text() != "ab" {
		t.Fatalf("Ctrl+D deleted the wrong grapheme: %q", v.draft.text())
	}
	v.op = &operation{startCancel: func() {}}
	feedInput(t, a, "\x03")
	if !v.op.cancelRequested || v.draft.text() != "ab" || a.exitRequested {
		t.Fatal("Ctrl+C didn't interrupt the active run and preserve the draft")
	}
	v.op = nil
	feedInput(t, a, "\x03")
	if len(v.draft.draft) != 0 || a.exitHint() != "" {
		t.Fatal("clearing input should not arm exit")
	}
	for _, key := range []string{"\x04", "\x03"} {
		feedInput(t, a, key)
		if a.exitHint() == "" || a.exitRequested {
			t.Fatal("first press didn't arm exit")
		}
		a.exitAt = time.Now().Add(-time.Second)
		if !a.expireExitHint() || a.exitHint() != "" {
			t.Fatal("exit hint didn't expire")
		}
		feedInput(t, a, key+key)
		if !a.exitRequested {
			t.Fatal("second press didn't exit")
		}
		a.exitRequested, a.exitAt = false, time.Time{}
	}
}

func TestInputVisualRowsAndHistory(t *testing.T) {
	v := &view{ready: true, inputWidth: 5, history: []block{
		{kind: userBlock, text: "旧消息"}, {kind: toolBlock, text: "不可召回"},
	}}
	a := &app{views: []*view{v}}
	feedInput(t, a, "abcde界👩‍💻\x10")
	if v.draft.cursor != 4 {
		t.Fatalf("wrong cell after moving up: %d", v.draft.cursor)
	}
	feedInput(t, a, "\x1b[A")
	if v.draft.text() != "旧消息" {
		t.Fatalf("history: %q", v.draft.text())
	}
	feedInput(t, a, "\x0e\x1b[B")
	if v.draft.text() != "abcde界👩‍💻" || v.draft.cursor != len(v.draft.draft) {
		t.Fatalf("draft not restored: %+v", v.draft)
	}
	feedInput(t, a, "\x1b\x1b")
	if v.draft.text() != "" {
		t.Fatal("double Escape didn't clear the draft")
	}
	v.queue = []string{"first", "last"}
	feedInput(t, a, "\x10")
	if v.draft.text() != "last" || !slices.Equal(v.queue, []string{"first"}) {
		t.Fatalf("didn't recall the last queued prompt: %q, %v", v.draft.text(), v.queue)
	}
	feedInput(t, a, "\x10")
	if v.draft.text() != "abcde界👩‍💻" {
		t.Fatal("cleared draft wasn't recallable")
	}
}

func TestInputKillYankAndNewlines(t *testing.T) {
	v := &view{ready: true}
	a := &app{views: []*view{v}}
	feedInput(t, a, "first second\x1bb\x0b")
	if v.draft.text() != "first " {
		t.Fatalf("Alt+B Ctrl+K: %q", v.draft.text())
	}
	feedInput(t, a, "\x19\x01\x1bf\x15")
	if v.draft.text() != " second" {
		t.Fatalf("Ctrl+Y Ctrl+A Alt+F Ctrl+U: %q", v.draft.text())
	}
	feedInput(t, a, "\x19\x05\x17\x19\\\r二\x1b[13;2u三\n四")
	if v.draft.text() != "first second\n二\n三\n四" {
		t.Fatalf("kill, yank and newline input: %q", v.draft.text())
	}
	feedInput(t, a, "\x13替换草稿\x13")
	if v.draft.text() != "first second\n二\n三\n四" || v.stash.text() != "替换草稿" {
		t.Fatal("draft swap lost input")
	}
}

func TestInputSearchLoadedPrompts(t *testing.T) {
	v := &view{ready: true, history: []block{
		{kind: userBlock, text: "Go test"}, {kind: assistantBlock, text: "go run"},
		{kind: userBlock, text: "go build"}, {kind: toolBlock, text: "go vet"},
	}}
	a := &app{views: []*view{v}}
	feedInput(t, a, "草稿\x12go\x12")
	if v.search == nil || v.search.match() != "Go test" {
		t.Fatalf("reverse search matched the wrong prompt: %+v", v.search)
	}
	feedInput(t, a, "\x1b[B")
	if v.search.match() != "go build" {
		t.Fatal("next result missing")
	}
	feedInput(t, a, "\x1b")
	if v.search != nil || v.draft.text() != "草稿" {
		t.Fatal("Escape lost original input")
	}
	feedInput(t, a, "\x12TEST\t")
	if v.search != nil || v.draft.text() != "Go test" {
		t.Fatal("Tab didn't fill the selected result")
	}
	v.op = &operation{waiting: true}
	feedInput(t, a, "\x12build\r")
	if v.draft.text() != "go build" || len(v.queue) != 0 || v.search != nil {
		t.Fatal("Enter in history must only fill the composer")
	}
	feedInput(t, a, "\r")
	if !slices.Equal(v.queue, []string{"go build"}) {
		t.Fatalf("search selection wasn't submitted: %v", v.queue)
	}
}

func TestInputCommandsAndPaste(t *testing.T) {
	v := &view{ready: true}
	a := &app{views: []*view{v, {ready: true}}, cfg: Config{Sessions: []sdk.SessionID{"a", "b"}}}
	feedInput(t, a, "\t?")
	if a.selected != 0 || a.help == nil {
		t.Fatal("Tab switched sessions or help didn't open")
	}
	feedInput(t, a, "\x1b")
	feedInput(t, a, "/\x1b[B\t")
	if v.draft.text() != "/resume" {
		t.Fatalf("Tab completion: %q", v.draft.text())
	}
	feedInput(t, a, "\x1b")
	if len(v.commands()) != 0 || v.draft.text() != "/resume" {
		t.Fatal("Escape should only close the menu")
	}
	feedInput(t, a, "\x03/he\r")
	if a.help == nil || v.draft.text() != "" {
		t.Fatal("Enter didn't select a command")
	}
	feedInput(t, a, "\x1b")
	feedInput(t, a, "\x1b[200~?\x07\x1b[201~!")
	if a.help != nil || v.draft.text() != "?!" {
		t.Fatalf("pasted control characters acted like shortcuts: %q", v.draft.text())
	}
	feedInput(t, a, "\x1b\t")
	if a.selected != 1 {
		t.Fatal("explicit session shortcut didn't switch")
	}
}
