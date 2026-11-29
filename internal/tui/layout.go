package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/rivo/uniseg"
)

const (
	beginFrame = "\x1b[?2026h\x1b[?25l\x1b[H"
	endFrame   = "\x1b[?2026l"
)

type tone string

const (
	normalTone  tone = ""
	brandTone   tone = "1;38;5;79"
	mutedTone   tone = "38;5;245"
	borderTone  tone = "38;5;67"
	activeTone  tone = "1;38;5;230;48;5;24"
	noticeTone  tone = "38;5;179"
	failureTone tone = "38;5;203"
	userTone    tone = "1;38;5;117"
	toolTone    tone = "38;5;115"
	codeTone    tone = "38;5;159;48;5;236"
)

type segment struct {
	text  string
	color tone
}

type viewport struct {
	top, total, height int
	pinned             bool
}

func (v *viewport) bottom() int { return max(0, v.total-v.height) }

func (v *viewport) move(kind keyKind) {
	if !v.pinned {
		v.top = v.bottom()
	}
	page := max(1, v.height-2)
	switch kind {
	case pageUp:
		v.top = max(0, v.top-page)
	case pageDown:
		v.top = min(v.bottom(), v.top+page)
	case followLatest:
		v.top = v.bottom()
	}
	v.pinned = v.top < v.bottom()
}

func (v *viewport) visible(total, height int) (int, int) {
	v.total, v.height = total, height
	if v.pinned {
		v.top = min(v.top, v.bottom())
	} else {
		v.top = v.bottom()
	}
	return v.top, min(total, v.top+height)
}

func (a *app) frame(rows, columns int) string {
	if rows <= 0 {
		rows = 24
	}
	if columns <= 0 {
		columns = 80
	}
	var out strings.Builder
	out.WriteString(beginFrame)
	line := 1
	margin := max(0, (columns-124)/2)
	if columns > 60 {
		margin = max(2, margin)
	}
	width := max(1, columns-1-2*margin)
	write := func(parts ...segment) {
		out.WriteString("\x1b[2K")
		if len(parts) != 0 {
			out.WriteString(strings.Repeat(" ", margin))
		}
		remaining := width
		for _, part := range parts {
			text := fitCells(part.text, remaining)
			remaining -= uniseg.StringWidth(text)
			if a.color && part.color != normalTone && text != "" {
				out.WriteString("\x1b[" + string(part.color) + "m")
				out.WriteString(text)
				out.WriteString("\x1b[0m")
			} else {
				out.WriteString(text)
			}
		}
		if line < rows {
			out.WriteString("\r\n")
		}
		line++
	}

	if rows < 8 || width < 22 {
		write(segment{"superagent", brandTone})
		if line <= rows {
			write(segment{"请扩大终端窗口", mutedTone})
		}
		for line <= rows {
			write()
		}
		out.WriteString(endFrame)
		return out.String()
	}

	write(a.title(width)...)
	if a.picker != nil {
		a.drawPicker(rows, width, margin, write, &out)
		out.WriteString(endFrame)
		return out.String()
	}
	a.tabs(width, write)
	write(segment{strings.Repeat("─", width), borderTone})

	v := a.views[a.selected]
	editing := v.ready && v.op == nil
	input := v.draft.layout(width-7, min(maxComposerRows, rows-7))
	visibleRows := rows - line + 1 - len(input.text) - 3
	// On short terminals the transcript yields space to the prompt dock.
	if visibleRows < 1 {
		input = v.draft.layout(width-7, 1)
		visibleRows = max(0, rows-line-3)
	}
	transcript := transcriptRows(v.transcript(), width-2)
	first, end := v.scroll.visible(len(transcript), visibleRows)
	// Short chats start at the top. The input stays in the same place during streaming.
	for _, item := range transcript[first:end] {
		write(segment{"  ", normalTone}, item)
	}
	for empty := visibleRows - (end - first); empty > 0; empty-- {
		write()
	}
	label := " 消息 "
	if !editing {
		label = " " + v.status + " "
	}
	if v.scroll.pinned {
		label += fmt.Sprintf("· 历史 %d/%d ", first+1, len(transcript))
	}
	write(segment{borderTop(label, width), borderTone})
	caretRow := line + input.row
	caretCol := margin + 5 + input.column
	for i, draft := range input.text {
		prompt := "  "
		color := normalTone
		if i == 0 {
			prompt = "> "
			if draft == "" && editing && len(input.text) == 1 {
				draft = "输入消息…"
				color = mutedTone
			}
		}
		write(
			segment{"│ ", borderTone}, segment{prompt, brandTone},
			segment{padCells(draft, width-6), color}, segment{" │", borderTone},
		)
	}
	write(segment{"╰" + strings.Repeat("─", width-2) + "╯", borderTone})
	write(segment{a.shortcuts(v, width), mutedTone})
	if editing {
		fmt.Fprintf(&out, "\x1b[%d;%dH\x1b[?25h", caretRow, caretCol)
	}
	out.WriteString(endFrame)
	return out.String()
}

func (a *app) title(width int) []segment {
	model := a.cfg.ModelID
	if model == "" {
		model = string(a.cfg.Request.Model)
	}
	meta := plain(model)
	if a.cfg.Workspace != "" {
		meta += "  ·  " + plain(filepath.Base(a.cfg.Workspace)) + "（只读）"
	}
	title := "superagent"
	meta = fitCells(meta, max(0, width-len(title)-3))
	if meta == "" {
		return []segment{{title, brandTone}}
	}
	gap := width - len(title) - uniseg.StringWidth(meta)
	return []segment{{title, brandTone}, {strings.Repeat(" ", gap), normalTone}, {meta, mutedTone}}
}

func (a *app) sessionLabel(index int) string {
	if name := a.views[index].title; name != "" {
		return plain(name)
	}
	return "新对话"
}

func (a *app) tabs(width int, write func(...segment)) {
	if len(a.cfg.Sessions) < 2 || a.selected >= len(a.cfg.Sessions) {
		v := a.views[a.selected]
		if v.status == "" || v.status == "空闲" {
			write(segment{a.sessionLabel(a.selected), brandTone})
		} else {
			badge := " · " + v.status
			label := fitCells(a.sessionLabel(a.selected), width-uniseg.StringWidth(badge))
			write(segment{label, brandTone}, segment{badge, statusTone(v.status)})
		}
		return
	}
	var tabs []segment
	used := 0
	for i := range a.cfg.Sessions {
		v := a.views[i]
		label := fitCells(a.sessionLabel(i), max(6, width/len(a.cfg.Sessions)-14))
		if v.status != "空闲" && v.status != "" {
			label += " · " + v.status
		}
		color := statusTone(v.status)
		if i == a.selected {
			label, color = "["+label+"]", activeTone
		}
		if i > 0 {
			tabs = append(tabs, segment{"    ", normalTone})
			used += 4
		}
		tabs = append(tabs, segment{label, color})
		used += uniseg.StringWidth(label)
	}
	if used > width {
		write(tabs[a.selected*2])
		for i := range a.cfg.Sessions {
			if i != a.selected {
				write(tabs[i*2])
				break
			}
		}
		return
	}
	write(tabs...)
}

func statusTone(status string) tone {
	switch status {
	case "运行失败", "启动失败", "创建失败", "历史不可用", "取消请求失败":
		return failureTone
	case "排队中", "可继续", "恢复排队中", "待保存", "待核对", "原进程占用":
		return noticeTone
	case "运行中", "恢复中", "取消中", "保存中", "已完成":
		return toolTone
	default:
		return mutedTone
	}
}

func (a *app) shortcuts(v *view, width int) string {
	hints := []string{"Ctrl+N 新对话", "Ctrl+S 历史"}
	if width < 30 {
		hints = []string{"/new", "/sessions"}
	}
	if len(a.cfg.Sessions) > 1 && a.selected < len(a.cfg.Sessions) {
		hints = []string{"Tab 切换"}
	}
	switch v.status {
	case "待保存":
		hints = append(hints, "Enter 重试保存")
	case "可继续", "原进程占用":
		hints = append(hints, "Enter 继续原 Run")
	default:
		if v.ready && v.op == nil {
			hints = append(hints, "Enter 发送")
		} else if v.op != nil && v.op.terminal == nil {
			hints = append(hints, "Esc 取消")
		}
	}
	hints = append(hints, "Ctrl+D 退出")
	if v.ready && v.op == nil && uniseg.StringWidth(strings.Join(hints, "   ")+"   Ctrl+J 换行") <= width {
		hints = append(hints, "Ctrl+J 换行")
	}
	if uniseg.StringWidth(strings.Join(hints, "   ")+"   PgUp/PgDn 滚动") <= width {
		hints = append(hints, "PgUp/PgDn 滚动")
	}
	return strings.Join(hints, "   ")
}

func borderTop(label string, width int) string {
	label = fitCells(label, width-4)
	return "╭─" + label + strings.Repeat("─", width-3-uniseg.StringWidth(label)) + "╮"
}

func padCells(value string, width int) string {
	value = fitCells(value, width)
	return value + strings.Repeat(" ", max(0, width-uniseg.StringWidth(value)))
}

func fitCells(text string, width int) string {
	if width <= 0 {
		return ""
	}
	used, end := 0, 0
	chars := uniseg.NewGraphemes(text)
	for chars.Next() {
		used += chars.Width()
		if used > width {
			break
		}
		_, end = chars.Positions()
	}
	return text[:end]
}

func wrapCells(text string, width int) []string {
	if text == "" {
		return []string{""}
	}
	var lines []string
	for text != "" {
		chars := uniseg.NewGraphemes(text)
		widthUsed, end, breakAt := 0, 0, 0
		for chars.Next() {
			if widthUsed+chars.Width() > width && end != 0 {
				break
			}
			widthUsed += chars.Width()
			_, end = chars.Positions()
			if chars.LineBreak() == uniseg.LineCanBreak {
				breakAt = end
			}
		}
		if end < len(text) && breakAt > 0 {
			end = breakAt
		}
		lines = append(lines, strings.TrimRight(text[:end], " "))
		text = text[end:]
	}
	return lines
}

func transcriptRows(lines []string, width int) []segment {
	rows := make([]segment, 0, len(lines))
	inCode := false
	currentTone := normalTone
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "你 · "):
			if len(rows) > 0 {
				rows = append(rows, segment{})
			}
			inCode, currentTone = false, userTone
		case strings.HasPrefix(line, "助手 · "):
			inCode, currentTone = false, normalTone
		case strings.HasPrefix(line, "工具 · "):
			inCode, currentTone = false, toolTone
		case strings.HasPrefix(line, "Run · "):
			inCode, currentTone = false, noticeTone
		case strings.HasPrefix(line, "RunID ") || strings.HasPrefix(line, "观察中断") || strings.HasPrefix(line, "预览"):
			inCode, currentTone = false, mutedTone
		}
		value := strings.TrimPrefix(line, "助手 · ")
		if fence, ok := strings.CutPrefix(strings.TrimSpace(value), "```"); ok {
			inCode = !inCode
			if inCode {
				label := strings.TrimSpace(fence)
				if label == "" {
					label = "代码"
				}
				rows = append(rows, segment{"  " + fitCells(label, width-2), mutedTone})
			}
			continue
		}
		color := currentTone
		if inCode {
			color = codeTone
		}
		if strings.HasPrefix(trimmed, "#") && !inCode {
			color = brandTone
		}
		for _, part := range wrapCells(line, width) {
			if inCode {
				part = padCells(part, width)
			}
			rows = append(rows, segment{part, color})
		}
	}
	return rows
}

func (v *view) transcript() []string {
	lines := append([]string(nil), v.history...)
	op := v.op
	if op == nil {
		return lines
	}
	if op.terminal != nil {
		lines = append(lines, op.finalLines...)
	} else {
		if op.input != "" {
			lines = append(lines, labeledLines("你", op.input)...)
		}
		for _, entry := range op.preview {
			if entry.tool.CallID != "" {
				lines = append(lines, toolEventLine(entry.tool))
			} else if entry.text != "" {
				lines = append(lines, labeledLines("助手", entry.text)...)
			}
		}
		if op.truncated {
			lines = append(lines, "预览已截断")
		}
		if op.interrupted {
			lines = append(lines, "观察中断，等待结果")
		}
	}
	if op.recovered && op.id != "" {
		lines = append(lines, "RunID "+string(op.id))
	}
	return lines
}
