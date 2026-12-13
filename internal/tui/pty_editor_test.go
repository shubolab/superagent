//go:build darwin || linux

package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

func TestPTYComposerAndResize(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	r := newRig(t, 1, 1, 3*time.Second)
	r.launch()
	r.send("\x1b[200~第一行\r\n第二行👩‍💻Z\x04\x1b[201~")
	r.expect("第一行", "第二行👩‍💻Z")
	r.noDispatch()
	r.send("\x1b[D\x7f\x1b\t")
	r.expect("[乙]")
	r.send("乙的草稿\x1b\t")
	r.expect("[甲]", "第一行", "第二行Z")
	if err := pty.Setsize(r.master, &pty.Winsize{Rows: 12, Cols: 42}); err != nil {
		t.Fatal(err)
	}
	frame := r.expect("第一行", "第二行Z", "\x1b[10;")
	if got := strings.Count(frame, "\x1b[2K"); got != 12 {
		t.Fatalf("resized frame has %d rows, want 12", got)
	}
	r.send("\r")
	call := r.called("第一行\n第二行Z", 1)
	call.text(numberedLines(25))
	r.expect("消息 25")
	r.send("\x1b[5~")
	r.expect("历史")
	call.text("\n最新输出")
	r.send("\x1b\t")
	r.expect("[乙]", "乙的草稿")
	r.send("\x1b\t")
	if frame = r.expect("[甲 · 运行中]", "历史"); strings.Contains(frame, "最新输出") {
		t.Fatal("background output jumped the history viewport to the bottom")
	}
	r.send("\x1b[1;5F")
	r.expect("最新输出")
	call.complete(numberedLines(25) + "\n最新输出")
	r.expect("[甲 · 已完成]", "最新输出")
}

func numberedLines(n int) string {
	var text strings.Builder
	for i := 1; i <= n; i++ {
		if i > 1 {
			text.WriteByte('\n')
		}
		fmt.Fprintf(&text, "消息 %02d", i)
	}
	return text.String()
}
