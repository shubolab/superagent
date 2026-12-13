package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	sdk "github.com/shubolab/superagent"
	"golang.org/x/term"
)

// Run opens the terminal until EOF, Ctrl+D or context cancellation.
func Run(ctx context.Context, in, out *os.File, cfg Config) error {
	a, err := open(ctx, cfg)
	if err != nil {
		return err
	}
	return a.terminal(in, out)
}

func (a *app) setTheme() {
	_, noColor := os.LookupEnv("NO_COLOR")
	terminal, depth := os.Getenv("TERM"), os.Getenv("COLORTERM")
	a.color = a.cfg.Theme != "none" && !noColor && terminal != "dumb"
	a.palette256 = depth != "truecolor" && depth != "24bit" &&
		(os.Getenv("TERM_PROGRAM") == "Apple_Terminal" || strings.HasSuffix(terminal, "-256color"))
}

func (a *app) terminal(in, out *os.File) (err error) {
	fd := int(in.Fd())
	if !term.IsTerminal(fd) || !term.IsTerminal(int(out.Fd())) {
		return errors.New("需要交互式终端")
	}
	state, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, term.Restore(fd, state)) }()
	if _, err := io.WriteString(out, enterScreen); err != nil {
		return err
	}
	defer func() {
		_, _ = io.WriteString(out, leaveScreen)
		for i, v := range a.views {
			if v.unsent {
				_, _ = fmt.Fprintf(out, "%s · 未发送\r\n", a.sessionLabel(i))
			}
		}
	}()
	parent := a.ctx
	// Keep the UI alive long enough to receive withdrawal confirmations on shutdown.
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	defer cancel()
	a.ctx = ctx

	a.setTheme()
	keys := readKeys(ctx, in)
	resize := time.NewTicker(120 * time.Millisecond)
	defer resize.Stop()
	a.loadSessions()
	dirty, previous := true, ""
	tick := false
	// 连续输入和流式文本只合并绘制，不合并按键。审批、提交和生命周期事件立即刷新。
	var redraw, typing <-chan time.Time
	approvals := a.cfg.Approvals
	columns, rows, _ := term.GetSize(int(out.Fd()))
	for {
		if dirty {
			frame := a.frame(rows, columns)
			if frame != previous {
				change := frame
				if tick && previous != "" {
					change = tickFrame(previous, frame)
				}
				if _, err := io.WriteString(out, change); err != nil {
					return err
				}
				previous = frame
			}
			dirty = false
		}
		tick = false
		select {
		case <-parent.Done():
			a.shutdown()
			return nil
		case key, ok := <-keys:
			if !ok {
				a.shutdown()
				return nil
			}
			if key.kind == editExternal {
				err := a.editExternal(parent, in, out, state)
				if key.resume != nil {
					close(key.resume)
				}
				if err != nil {
					a.shutdown()
					return err
				}
				previous = ""
			} else {
				a.key(key)
				if key.kind == reconnect {
					previous = ""
				}
				if a.exitRequested {
					a.shutdown()
					return nil
				}
			}
			if key.kind == insert && !key.pasted && len(a.approvals) == 0 {
				if typing == nil {
					typing = time.After(12 * time.Millisecond)
				}
			} else {
				dirty = true
			}
		case <-typing:
			typing, dirty = nil, true
		case request, ok := <-approvals:
			if !ok {
				approvals = nil
				continue
			}
			a.requestApproval(request)
			dirty = true
		case update := <-a.inbox:
			a.apply(update)
			if event, ok := update.value.(sdk.Event); ok && event.Kind == sdk.EventTextDelta {
				if update.index == a.selected && redraw == nil {
					redraw = time.After(30 * time.Millisecond)
				}
			} else {
				dirty = true
			}
		case <-redraw:
			redraw, dirty = nil, true
		case <-resize.C:
			dirty = a.expireExitHint() || len(a.approvals) > 0 || a.views[a.selected].interruptible()
			width, height, err := term.GetSize(int(out.Fd()))
			if err == nil && (width != columns || height != rows) {
				columns, rows, dirty = width, height, true
			} else {
				tick = dirty && len(a.approvals) == 0 && typing == nil && redraw == nil
			}
		}
	}
}

// 等待模型或命令时通常只有进度所在行变化。保留输入光标，避免每次闪动都重写长对话。
func tickFrame(before, after string) string {
	old, next := strings.Split(before, "\r\n"), strings.Split(after, "\r\n")
	if len(old) != len(next) || old[0] != next[0] || old[len(old)-1] != next[len(next)-1] {
		return after
	}
	changed := -1
	for i, line := range next {
		if old[i] == line {
			continue
		}
		if changed != -1 {
			return after
		}
		changed = i
	}
	if changed < 0 {
		return ""
	}
	return fmt.Sprintf("\x1b[?2026h\x1b7\x1b[%d;1H%s\x1b8%s", changed+1, next[changed], endFrame)
}
