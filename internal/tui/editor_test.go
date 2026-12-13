//go:build darwin || linux

package tui

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/term"
)

func TestExternalEditorTakesTerminal(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	state, err := term.MakeRaw(int(slave.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer term.Restore(int(slave.Fd()), state)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tmp := t.TempDir()
	editor := filepath.Join(tmp, "test editor")
	if err := os.WriteFile(editor, []byte(`#!/bin/sh
[ -t 0 ] && [ -t 1 ] || exit 1
IFS= read -r initial < "$1" || exit 2
printf 'ready\n'
IFS= read -r answer || exit 3
printf '%s\n%s\n' "$initial" "$answer" > "$1"
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EDITOR", editor)
	t.Setenv("TMPDIR", tmp)
	v := &view{ready: true}
	v.draft.replace("原稿")
	a := &app{views: []*view{v}}
	keys := readKeys(ctx, slave)
	if _, err := master.WriteString("\x07"); err != nil {
		t.Fatal(err)
	}
	first := <-keys
	if first.kind != editExternal || first.resume == nil {
		t.Fatal("Ctrl+G didn't pause the reader")
	}
	answer := make(chan error, 1)
	go func() {
		line, err := bufio.NewReader(master).ReadString('\n')
		if err == nil && strings.Contains(line, "ready") {
			_, err = master.WriteString("编辑内容\r")
		}
		answer <- err
	}()
	if err := a.editExternal(ctx, slave, slave, state); err != nil {
		t.Fatal(err)
	}
	close(first.resume)
	if ctx.Err() != nil || v.draft.text() != "原稿\n编辑内容" || v.notice != "" {
		t.Fatalf("external edit failed: %q %q %v", v.draft.text(), v.notice, ctx.Err())
	}
	if err := <-answer; err != nil {
		t.Fatal(err)
	}
	if _, err := master.WriteString("x\x07"); err != nil {
		t.Fatal(err)
	}
	if k := <-keys; k.kind != insert || k.text != "x" {
		t.Fatalf("terminal input didn't resume: %+v", k)
	}
	second := <-keys
	if second.kind != editExternal {
		t.Fatalf("expected a second editor request: %+v", second)
	}
	t.Setenv("EDITOR", "/usr/bin/false")
	if err := a.editExternal(ctx, slave, slave, state); err != nil {
		t.Fatal(err)
	}
	if v.draft.text() != "原稿\n编辑内容" || !strings.Contains(v.notice, "保留草稿") {
		t.Fatalf("failure lost the draft: %q %q", v.draft.text(), v.notice)
	}
	if files, err := os.ReadDir(tmp); err != nil || len(files) != 1 || files[0].Name() != filepath.Base(editor) {
		t.Fatalf("temporary file left behind: %v %v", files, err)
	}
}
