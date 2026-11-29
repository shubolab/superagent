package tui

import (
	"fmt"
	"strings"

	"github.com/rivo/uniseg"
)

func (a *app) drawPicker(rows, width, margin int, write func(...segment), out *strings.Builder) {
	p := a.picker
	write(segment{borderTop(" 历史对话 ", width), borderTone})
	input := p.query.layout(width-7, 1)
	query, color := input.text[0], normalTone
	if query == "" {
		query, color = "搜索标题或会话 ID", mutedTone
	}
	write(segment{"│ ", borderTone}, segment{"> ", brandTone}, segment{padCells(query, width-6), color}, segment{" │", borderTone})
	write(segment{"├" + strings.Repeat("─", width-2) + "┤", borderTone})
	room := rows - 6
	choices := a.sessionChoices()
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
		write(segment{"│ ", borderTone}, segment{padCells(text, width-4), mutedTone}, segment{" │", borderTone})
		room--
	} else {
		p.selected = min(p.selected, len(choices)-1)
		p.first = min(p.first, max(0, len(choices)-room))
		p.first = max(0, min(p.first, p.selected), p.selected-room+1)
		for i := p.first; i < min(p.first+room, len(choices)); i++ {
			item := choices[i]
			mark, color := "  ", normalTone
			if i == p.selected {
				mark, color = "› ", activeTone
			}
			badge := ""
			if index := a.viewIndex(item.id); index >= 0 {
				v := a.views[index]
				if v.op != nil {
					badge = v.status
				} else if index == a.selected {
					badge = "当前"
				}
			}
			if badge == "" && !item.updated.IsZero() && width >= 34 {
				badge = item.updated.Local().Format("01-02 15:04")
			}
			if badge != "" {
				badge = "  " + badge
			}
			title := padCells(item.title, width-6-uniseg.StringWidth(badge))
			write(segment{"│ ", borderTone}, segment{mark + title, color}, segment{badge, mutedTone}, segment{" │", borderTone})
		}
		room -= min(room, len(choices)-p.first)
	}
	for range room {
		write(segment{"│" + strings.Repeat(" ", width-2) + "│", borderTone})
	}
	write(segment{"╰" + strings.Repeat("─", width-2) + "╯", borderTone})
	write(segment{"↑↓ 选择   Enter 打开   Esc 返回", mutedTone})
	fmt.Fprintf(out, "\x1b[3;%dH\x1b[?25h", margin+5+input.column)
}
