package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

func (a *app) drawPicker(rows, width, margin int, write func(...segment), out *strings.Builder) {
	p := a.picker
	choices := a.sessionChoices()
	room := rows - 6
	spacious := rows >= 11
	if spacious {
		room -= 3
	}
	visible := min(max(1, len(choices)), room/2)
	free := room - 2*visible
	lines := a.views[a.selected].transcript(width)
	lines = lines[max(0, len(lines)-free):]
	for _, line := range lines {
		write(line...)
	}
	for i := len(lines); i < free; i++ {
		write()
	}

	write(segment{strings.Repeat("▔", width), borderTone})
	write(segment{"  恢复会话", brandTone})
	caretRow := free + 4
	if spacious {
		write()
		caretRow++
	}
	input := p.query.layout(width-4, 1)
	query, color := input.text[0], normalTone
	if p.query.text() == "" {
		query, color = "输入以搜索", mutedTone
	}
	write(segment{"  ⌕ ", mutedTone}, segment{query, color})
	workspace := "全部对话"
	if a.cfg.Workspace != "" {
		workspace = "当前工作区 · " + plain(filepath.Base(a.cfg.Workspace))
	}
	write(segment{"  " + workspace, mutedTone})
	if spacious {
		write()
	}
	if len(choices) == 0 {
		text := "暂无历史对话"
		switch {
		case p.loading:
			text = "正在读取…"
		case p.err != nil:
			text = "历史读取失败"
		case p.query.text() != "":
			text = "没有匹配的对话"
		}
		write(segment{"  " + text, mutedTone})
		write()
	} else {
		p.selected = min(p.selected, len(choices)-1)
		p.first = min(p.first, len(choices)-visible)
		p.first = max(0, min(p.first, p.selected), p.selected-visible+1)
		for i := p.first; i < p.first+visible; i++ {
			item := choices[i]
			mark, color := "    ", normalTone
			if i == p.selected {
				mark, color = "  ❯ ", activeTone
			}
			write(segment{mark + plain(item.title), color})
			var details []string
			if !item.updated.IsZero() {
				details = append(details, sessionAge(time.Since(item.updated)))
			}
			if index := a.viewIndex(item.id); index >= 0 {
				v := a.views[index]
				switch {
				case v.op != nil:
					details = append(details, v.status)
				case len(v.queue) > 0:
					details = append(details, fmt.Sprintf("已暂停 %d 条", len(v.queue)))
				case index == a.selected:
					details = append(details, "当前")
				}
			}
			if item.title != string(item.id) {
				details = append(details, plain(string(item.id)))
			}
			write(segment{"    " + strings.Join(details, " · "), mutedTone})
		}
	}
	if spacious {
		write()
	}
	write(segment{"  ↑↓ 选择 · Enter 打开 · Esc 取消", mutedTone})
	fmt.Fprintf(out, "\x1b[%d;%dH\x1b[?25h", caretRow, margin+5+input.column)
}

func sessionAge(elapsed time.Duration) string {
	switch {
	case elapsed < time.Second:
		return "刚刚"
	case elapsed < time.Minute:
		return fmt.Sprintf("%d 秒前", elapsed/time.Second)
	case elapsed < time.Hour:
		return fmt.Sprintf("%d 分钟前", elapsed/time.Minute)
	case elapsed < 24*time.Hour:
		return fmt.Sprintf("%d 小时前", elapsed/time.Hour)
	default:
		return fmt.Sprintf("%d 天前", elapsed/(24*time.Hour))
	}
}
