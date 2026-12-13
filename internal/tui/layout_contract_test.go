package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/rivo/uniseg"
	sdk "github.com/shubolab/superagent"
)

func codingScreen() *app {
	return &app{views: []*view{{ready: true}}, cfg: Config{
		Request:   sdk.StartRequest{Tools: []sdk.ToolRef{"command"}},
		Approvals: make(chan Approval), ModelID: "test-model", Workspace: "/repo", ContextTokens: 128000,
	}}
}

// 截取无色终端的一帧，同时检查是否发生整行溢出或漏擦。
func screenRows(t *testing.T, a *app, rows, cols, y, x int) []string {
	t.Helper()
	frame := a.frame(rows, cols)
	if x != 0 {
		end := fmt.Sprintf("\x1b[%d;%dH\x1b[?25h", y, x) + endFrame
		if !strings.HasSuffix(frame, end) {
			t.Fatalf("cursor missing at row %d column %d: %q", y, x, frame)
		}
		frame = strings.TrimSuffix(frame, end)
	} else {
		frame = strings.TrimSuffix(frame, endFrame)
	}
	lines := strings.Split(strings.TrimPrefix(frame, beginFrame), "\r\n")
	if len(lines) != rows {
		t.Fatalf("frame has %d lines, want %d", len(lines), rows)
	}
	for i, line := range lines {
		text, ok := strings.CutPrefix(line, "\x1b[2K")
		if !ok || uniseg.StringWidth(text) > cols {
			t.Fatalf("bad line %d: %q", i+1, line)
		}
		lines[i] = text
	}
	return lines
}

func TestConversationScreenGeometry(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {100, 28}, {140, 40}, {22, 8}, {42, 12}} {
		width, rows := size[0], size[1]
		a := codingScreen()
		lines := screenRows(t, a, rows, width, rows-2, 3)
		rule := strings.Repeat("─", width)
		if lines[rows-4] != rule || lines[rows-3] != "❯ " || lines[rows-2] != rule {
			t.Fatalf("misaligned input at %dx%d: %q", width, rows, lines)
		}
		if width >= 80 {
			if strings.Index(lines[1], "SuperAgent") < 0 || uniseg.StringWidth(strings.Split(lines[1], "SuperAgent")[0]) != 11 ||
				!strings.Contains(lines[2], "test-model") || !strings.Contains(lines[3], "/repo") || !strings.Contains(lines[rows-1], "手动审批") {
				t.Fatalf("incorrect header or mode: %q", lines)
			}
			feedInput(t, a, "?")
			helpRows := 7
			if width == 80 {
				helpRows = 9
			}
			help := screenRows(t, a, rows, width, rows-helpRows-1, 3)
			if help[rows-helpRows-2] != "❯ " || !strings.Contains(help[rows-helpRows], "!  本机命令") || !strings.Contains(help[rows-helpRows], "Ctrl+U") {
				t.Fatalf("help dislocated: %q", help)
			}
			feedInput(t, a, "/")
			menu := screenRows(t, a, rows, width, rows-2, 4)
			if a.help != nil || !strings.Contains(menu[rows-9], "❯ /clear") || !strings.Contains(menu[rows-8], "/resume") {
				t.Fatalf("typing from help did not open the command menu: %q", menu)
			}
			feedInput(t, a, "\x15\x0f")
			details := screenRows(t, a, rows, width, 0, 0)
			if details[rows-2] != rule || !strings.Contains(details[rows-1], "Ctrl+O 返回") {
				t.Fatalf("bad transcript footer: %q", details)
			}
		}
	}
}

func TestPromptHistoryPreviewAndScope(t *testing.T) {
	a := codingScreen()
	v := a.views[0]
	v.history = []block{{kind: userBlock, text: "当前输入"}, {kind: assistantBlock, text: "私有结果"}}
	a.views = append(a.views, &view{ready: true, history: []block{{kind: userBlock, text: "!echo 其他\n第二行"}}})
	feedInput(t, a, "草稿\x12其他")
	lines := screenRows(t, a, 24, 80, 22, 9)
	if !strings.Contains(lines[4], "已载入会话") || !strings.Contains(lines[12], "❯ !echo 其他") || !strings.Contains(lines[15], "第二行") || !strings.Contains(lines[21], "⌕ 其他") {
		t.Fatalf("missing history preview: %q", lines)
	}
	feedInput(t, a, "\x13")
	if v.search.match() != "" || !strings.Contains(a.frame(24, 80), "没有匹配") {
		t.Fatal("scope not restricted to current conversation")
	}
	screenRows(t, a, 8, 22, 6, 9)
	feedInput(t, a, "\x13\r")
	if v.search != nil || v.op != nil || v.draft.text() != "!echo 其他\n第二行" {
		t.Fatal("history lookup must restore without running the command")
	}
}

func TestSystemTerminalColorFallback(t *testing.T) {
	a := codingScreen()
	a.color, a.palette256 = true, true
	a.views[0].history = []block{{kind: userBlock, text: "你好"}, {kind: assistantBlock, text: "收到"}}
	frame := a.frame(24, 80)
	if strings.Contains(frame, "38;2;") || strings.Contains(frame, "48;2;") || !strings.Contains(frame, "48;5;237") {
		t.Fatalf("bad indexed colors: %q", frame)
	}
}

func TestMultiSessionTabs(t *testing.T) {
	a := codingScreen()
	a.cfg.Sessions = []sdk.SessionID{"one", "two", "three", "four"}
	a.views = nil
	for _, id := range a.cfg.Sessions {
		a.views = append(a.views, &view{id: id, title: string(id), session: &sdk.Session{}, ready: true})
	}
	a.selected = 3
	frame := a.frame(16, 26)
	if !strings.Contains(frame, "[four]") || !strings.Contains(frame, "4/4") {
		t.Fatalf("narrow terminal lost the current session: %s", frame)
	}
	feedInput(t, a, "\x1b\t")
	if a.selected != 0 {
		t.Fatal("did not wrap around to first session")
	}
	feedInput(t, a, "/new\r")
	if a.selected != 4 || a.showTabs() {
		t.Fatal("new session was hidden by the startup tabs")
	}
	feedInput(t, a, "extra\x1b\t")
	frame = a.frame(30, 100)
	if !strings.Contains(frame, "恢复会话") || !strings.Contains(frame, "extra") || !strings.Contains(frame, "four") {
		t.Fatalf("picker missing open sessions: %s", frame)
	}
}
