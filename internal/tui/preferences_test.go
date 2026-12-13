package tui

import (
	"context"
	"os"
	"strings"
	"testing"

	sdk "github.com/shubolab/superagent"
)

func TestDefaultPermissionForSessions(t *testing.T) {
	cfg := codingScreen().cfg
	cfg.Client, cfg.Request.Model = new(sdk.Client), "test"
	cfg.PermissionMode = "accept_edits"
	a, err := open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if a.views[0].permission != acceptEdits {
		t.Fatal("fresh session ignored default edit mode")
	}
	feedInput(t, a, "\x1b[Z/clear\r")
	if a.views[a.selected].permission != acceptEdits {
		t.Fatal("clearing an empty session did not restore the default")
	}

	cfg.PermissionMode, cfg.Bypass = "plan", true
	cfg.Sessions = []sdk.SessionID{"one", "two"}
	a, err = open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if a.views[0].permission != bypass || a.views[1].permission != planOnly {
		t.Fatal("startup bypass must only affect the first session")
	}
	a.cycleMode()
	a.newSession()
	if a.views[a.selected].permission != planOnly || a.views[0].permission != manual {
		t.Fatal("a new session inherited the prior session's permissions")
	}
	a.services.open = func(*sdk.Client, context.Context, sdk.SessionID, sdk.SessionConfig) (*sdk.Session, error) {
		return nil, context.Canceled
	}
	a.selectSession(sessionChoice{id: "saved"})
	if a.views[a.selected].permission != planOnly {
		t.Fatal("restored session ignored plan mode")
	}
	a.selectSession(sessionChoice{id: "one"})
	if a.views[a.selected].permission != manual {
		t.Fatal("switching sessions reset a live session's permissions")
	}

	cfg.Bypass, cfg.Approvals = false, nil
	a, err = open(t.Context(), cfg)
	if err != nil || a.views[0].permission != manual {
		t.Fatalf("non-coding sessions must remain manual: %v", err)
	}
}

func TestTerminalTheme(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("TERM_PROGRAM", "")
	t.Setenv("NO_COLOR", "")
	if err := os.Unsetenv("NO_COLOR"); err != nil {
		t.Fatal(err)
	}
	a := codingScreen()
	a.views[0].history = []block{{kind: userBlock, text: "你好"}, {kind: assistantBlock, text: "收到"}}
	for _, tc := range []struct{ theme, colorTerm, want string }{
		{"auto", "truecolor", "48;2;55;55;55"},
		{"dark", "24bit", "48;2;55;55;55"},
		{"light", "truecolor", "48;2;234;237;242"},
		{"light", "", "48;5;255"},
		{"dark", "", "48;5;237"},
	} {
		t.Setenv("COLORTERM", tc.colorTerm)
		a.cfg.Theme = tc.theme
		a.setTheme()
		frame := a.frame(24, 80)
		if !strings.Contains(frame, tc.want) || (tc.colorTerm == "" && (strings.Contains(frame, "38;2;") || strings.Contains(frame, "48;2;"))) {
			t.Fatalf("bad palette for %+v: %q", tc, frame)
		}
	}
	t.Setenv("TERM", "xterm")
	t.Setenv("TERM_PROGRAM", "Apple_Terminal")
	a.setTheme()
	if !a.palette256 {
		t.Fatal("Apple Terminal without truecolor must use indexed colors")
	}
	plain := func(theme string) {
		t.Helper()
		a.cfg.Theme = theme
		a.setTheme()
		if frame := a.frame(24, 80); strings.Contains(frame, "\x1b[38;") || !strings.Contains(frame, "❯ 你好") {
			t.Fatalf("unexpected color output for %q: %q", theme, frame)
		}
	}
	plain("none")
	t.Setenv("TERM", "dumb")
	plain("light")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "")
	plain("dark")
}
