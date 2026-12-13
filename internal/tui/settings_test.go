package tui

import (
	"strings"
	"testing"
)

func TestConfigPanel(t *testing.T) {
	a := codingScreen()
	a.cfg.ConfigPath = "/home/user/config.yaml"
	a.cfg.Settings = "model: test\npermission_mode: manual\ncontext_tokens: 500000\n"
	v := a.views[0]
	v.permission = bypass
	feedInput(t, a, "/co")
	if !strings.Contains(a.frame(24, 80), "/config") {
		t.Fatal("missing config command")
	}
	feedInput(t, a, "\t\r")
	panel := strings.Join(screenRows(t, a, 24, 80, 0, 0), "\n")
	for _, want := range []string{"当前配置", "当前会话", "Bypass · 免审批", a.cfg.ConfigPath, "permission_mode: manual", "context_tokens: 500000", "Esc 返回"} {
		if !strings.Contains(panel, want) {
			t.Fatalf("missing %q: %s", want, panel)
		}
	}
	feedInput(t, a, "\x1b")
	if a.help != nil || v.op != nil || len(v.queue) != 0 || v.draft.text() != "" || v.permission != bypass {
		t.Fatal("viewing settings changed the conversation or its permissions")
	}
	feedInput(t, a, "?")
	if !strings.Contains(a.frame(24, 80), "/config") || strings.Contains(a.frame(24, 80), a.cfg.ConfigPath) {
		t.Fatal("normal help replaced by settings")
	}
}

func TestConfigPanelPages(t *testing.T) {
	a := codingScreen()
	a.cfg.ConfigPath = "/tmp/\x1b[2Jconfig.yaml"
	a.cfg.Settings = "model: test\x1b[31m\n" + strings.Repeat("item: value\n", 12) + "parallel: 2"
	feedInput(t, a, "/config\r")
	rows := screenRows(t, a, 8, 42, 0, 0)
	panel := strings.Join(rows, "\n")
	if strings.Contains(panel, "\x1b") || !strings.Contains(panel, "PgUp/PgDn") || strings.Contains(panel, "parallel: 2") {
		t.Fatalf("bad first page: %q", panel)
	}
	for i := 0; i < 4; i++ {
		feedInput(t, a, "\x1b[6~")
	}
	if !strings.Contains(a.frame(8, 42), "parallel: 2") {
		t.Fatal("last setting missing")
	}
	for i := 0; i < 6; i++ {
		feedInput(t, a, "\x1b[5~")
	}
	if !strings.Contains(a.frame(8, 42), "当前会话") {
		t.Fatal("could not return to first page")
	}
	screenRows(t, a, 8, 22, 0, 0)
	feedInput(t, a, "\r")
	if a.help != nil || a.views[0].op != nil {
		t.Fatal("Enter dispatched instead of closing settings")
	}
}
