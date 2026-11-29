package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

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
	if _, err := io.WriteString(out, "\x1b[?1049h\x1b[?7l\x1b[?2004h\x1b[2J"); err != nil {
		return err
	}
	defer func() {
		_, _ = io.WriteString(out, "\x1b[0m\x1b[?25h\x1b[?2004l\x1b[?7h\x1b[?1049l")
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

	_, noColor := os.LookupEnv("NO_COLOR")
	a.color = !noColor && os.Getenv("TERM") != "dumb"
	keys := readKeys(ctx, in)
	resize := time.NewTicker(120 * time.Millisecond)
	defer resize.Stop()
	a.loadSessions()
	dirty, previous := true, ""
	columns, rows, _ := term.GetSize(int(out.Fd()))
	for {
		if dirty {
			frame := a.frame(rows, columns)
			if frame != previous {
				if _, err := io.WriteString(out, frame); err != nil {
					return err
				}
				previous = frame
			}
			dirty = false
		}
		select {
		case <-parent.Done():
			a.shutdown()
			return nil
		case key, ok := <-keys:
			if !ok || key.kind == quit {
				a.shutdown()
				return nil
			}
			a.key(key)
			dirty = true
		case update := <-a.inbox:
			a.apply(update)
			dirty = true
		case <-resize.C:
			width, height, err := term.GetSize(int(out.Fd()))
			if err == nil && (width != columns || height != rows) {
				columns, rows, dirty = width, height, true
			}
		}
	}
}
