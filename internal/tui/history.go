package tui

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// 历史只使用当前会话已载入的用户输入，不能从助手或工具文本中召回命令。
func (v *view) prompts() []string {
	var prompts []string
	add := func(s string) {
		if s != "" && (len(prompts) == 0 || prompts[len(prompts)-1] != s) {
			prompts = append(prompts, s)
		}
	}
	add(v.cleared)
	if v.op != nil {
		add(v.op.input)
	}
	for i := len(v.history) - 1; i >= 0; i-- {
		if v.history[i].kind == userBlock {
			add(v.history[i].text)
		}
	}
	return prompts
}

func (v *view) resetRecall() {
	v.recallIndex, v.beforeRecall = 0, composer{}
	v.commandIndex, v.commandsHidden = 0, false
}

func (v *view) clearDraft() {
	v.cleared = v.draft.text()
	v.draft, v.notice, v.escapeAt = composer{}, "", time.Time{}
	v.resetRecall()
}

func (v *view) editDraft(key keyEvent) {
	v.notice = ""
	if key.kind == moveUp || key.kind == moveDown {
		if !v.draft.vertical(key.kind, v.inputWidth) {
			v.recall(key.kind)
		}
		return
	}
	before := v.draft.text()
	v.draft.edit(key)
	if before != v.draft.text() {
		v.resetRecall()
		v.commandsHidden = key.pasted
	}
}

func (v *view) recall(direction keyKind) {
	if direction == moveUp && len(v.draft.draft) == 0 && len(v.queue) > 0 {
		i := len(v.queue) - 1
		v.draft.replace(v.queue[i])
		v.queue = v.queue[:i]
		v.resetRecall()
		v.commandsHidden = true
		return
	}
	entries := v.prompts()
	if direction == moveUp {
		if v.recallIndex >= len(entries) {
			return
		}
		if v.recallIndex == 0 {
			v.beforeRecall = v.draft
		}
		v.recallIndex++
	} else if v.recallIndex > 0 {
		v.recallIndex--
	} else {
		return
	}
	if v.recallIndex == 0 || v.recallIndex > len(entries) {
		v.draft = v.beforeRecall
		v.resetRecall()
	} else {
		v.fillPrompt(entries[v.recallIndex-1])
	}
}

func (v *view) fillPrompt(text string) bool {
	if utf8.RuneCountInString(text) > maxDraftRunes {
		v.notice = "该消息超过输入长度上限，未回填"
		return false
	}
	v.draft.replace(text)
	v.commandsHidden = true
	return true
}

type historySearch struct {
	entries     []string
	sessionOnly bool
	query       composer
	index       int
}

func (s *historySearch) match() string {
	if s.index < 0 || s.index >= len(s.entries) {
		return ""
	}
	return s.entries[s.index]
}

func (a *app) searchKey(v *view, key keyEvent) {
	s := v.search
	switch key.kind {
	case interrupt, cancelRun:
		v.search = nil
	case reverseSearch, moveUp:
		s.index = min(s.index+1, max(0, len(s.entries)-1))
	case moveDown:
		s.index = max(0, s.index-1)
	case toggleStash:
		s.sessionOnly = !s.sessionOnly
		a.filterHistory(v)
	case completeCommand, moveRight, submit:
		matched := s.match()
		if matched == "" || !v.editable() {
			return
		}
		v.search = nil
		v.resetRecall()
		v.fillPrompt(matched)
	default:
		if key.kind == quit {
			key.kind = deleteForward
		}
		if key.kind == insert {
			key.text = strings.ReplaceAll(key.text, "\n", " ")
		}
		before := s.query.text()
		s.query.edit(key)
		if before != s.query.text() {
			a.filterHistory(v)
		}
	}
}

// 搜索范围只包含终端已经载入的用户输入，优先列出当前会话。
func (a *app) filterHistory(v *view) {
	s := v.search
	q := strings.ToLower(s.query.text())
	s.index, s.entries = 0, nil
	add := func(source *view) {
		for _, text := range source.prompts() {
			if q == "" || strings.Contains(strings.ToLower(text), q) {
				s.entries = append(s.entries, text)
			}
		}
	}
	add(v)
	if !s.sessionOnly {
		for _, other := range a.views {
			if other != v {
				add(other)
			}
		}
	}
}

func (s *historySearch) render(rows, width int, write func(...segment), out *strings.Builder) {
	scope := "已载入会话"
	if s.sessionOnly {
		scope = "当前会话"
	}
	preview := min(6, max(0, rows-10))
	count := min(8, rows-7-preview)
	for i := 0; i < rows-count-preview-7; i++ {
		write()
	}
	write(segment{strings.Repeat("─", width), borderTone})
	write(segment{"  搜索输入 · " + scope, activeTone})
	first := max(0, s.index-count+1)
	for i := first + count - 1; i >= first; i-- {
		switch {
		case i == 0 && len(s.entries) == 0:
			write(segment{"    没有匹配的输入", mutedTone})
		case i >= len(s.entries):
			write()
		case i == s.index:
			write(segment{"  ❯ " + plain(s.entries[i]), activeTone})
		default:
			write(segment{"    " + plain(s.entries[i]), normalTone})
		}
	}
	edge := strings.Repeat("─", width-6)
	write(segment{"  ╭" + edge + "╮", borderTone})
	printed := 0
	for line := range strings.SplitSeq(s.match(), "\n") {
		if printed == preview {
			break
		}
		for _, part := range wrapCells(plain(line), width-8) {
			if printed == preview {
				break
			}
			write(segment{"  │ ", borderTone}, segment{padCells(part, width-8), normalTone}, segment{" │", borderTone})
			printed++
		}
	}
	for ; printed < preview; printed++ {
		write(segment{"  │" + strings.Repeat(" ", width-6) + "│", borderTone})
	}
	write(segment{"  ╰" + edge + "╯", borderTone})
	input := s.query.layout(width-4, 1)
	text, color := input.text[0], normalTone
	if s.query.text() == "" {
		text, color = "筛选历史输入…", mutedTone
	}
	write(segment{"  ⌕ ", mutedTone}, segment{text, color})
	write()
	hint := "↑↓ 选择 · Ctrl+S 切换范围 · Enter 回填 · Esc 取消"
	if width < 52 {
		hint = "Enter 回填 · Esc 取消"
	}
	write(segment{"  " + hint, mutedTone})
	fmt.Fprintf(out, "\x1b[%d;%dH\x1b[?25h", rows-2, 5+input.column)
}
