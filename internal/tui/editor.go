package tui

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"
)

const (
	enterScreen = "\x1b[?1049h\x1b[?7l\x1b[?2004h\x1b[2J"
	leaveScreen = "\x1b[0m\x1b[?25h\x1b[?2004l\x1b[?7h\x1b[?1049l"
)

// 读键协程已暂停。编辑器独占终端，返回后只回填草稿，不自动提交。
func (a *app) editExternal(ctx context.Context, in, out *os.File, state *term.State) (err error) {
	if a.confirmBypass || a.pendingApproval() != nil || a.help != nil || a.picker != nil {
		return nil
	}
	v := a.views[a.selected]
	if !v.editable() || v.search != nil || v.reader != nil {
		return nil
	}
	a.exitAt, v.prefixAt, v.escapeAt = time.Time{}, time.Time{}, time.Time{}
	if v.details {
		v.details, v.wrappedWidth = false, 0
	}
	original := v.draft.text()
	f, err := os.CreateTemp("", "superagent-*.md")
	if err != nil {
		v.notice = "无法创建编辑文件，已保留草稿"
		return nil
	}
	defer os.Remove(f.Name())
	_, err = io.WriteString(f, original+"\n")
	if errors.Join(err, f.Close()) != nil {
		v.notice = "无法写入编辑文件，已保留草稿"
		return nil
	}
	fd := int(in.Fd())
	if _, err = io.WriteString(out, leaveScreen); err != nil {
		return err
	}
	if err = term.Restore(fd, state); err != nil {
		return err
	}
	defer func() {
		_, rawErr := term.MakeRaw(fd)
		_, screenErr := io.WriteString(out, enterScreen)
		err = errors.Join(err, rawErr, screenErr)
	}()
	editor := strings.TrimSpace(os.Getenv("EDITOR"))
	if editor == "" {
		editor = strings.TrimSpace(os.Getenv("VISUAL"))
	}
	if editor == "" {
		editor = "vi"
	}
	// 支持 code --wait 等常见参数，不把文件名或消息内容交给 shell 展开。
	args := []string{editor}
	if _, err := exec.LookPath(editor); err != nil {
		args = strings.Fields(editor)
	}
	cmd := exec.CommandContext(ctx, args[0], append(args[1:], f.Name())...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, out
	if err := cmd.Run(); err != nil {
		v.notice = "外部编辑器启动或保存失败，已保留草稿"
		return nil
	}
	saved, err := os.Open(f.Name())
	if err != nil {
		v.notice = "无法读取编辑文件，已保留草稿"
		return nil
	}
	defer saved.Close()
	data, err := io.ReadAll(io.LimitReader(saved, maxDraftRunes*utf8.UTFMax+3))
	text := strings.TrimSuffix(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if err != nil || !utf8.Valid(data) || strings.ContainsRune(text, 0) || utf8.RuneCountInString(text) > maxDraftRunes {
		v.notice = "编辑内容无效或超过长度上限，已保留草稿"
		return nil
	}
	if text != original {
		v.draft.replace(text)
		v.resetRecall()
		v.commandsHidden = true
	}
	v.notice = ""
	return nil
}
