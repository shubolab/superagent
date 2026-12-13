package tui

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

const maxDraftRunes = 4096
const maxComposerRows = 5

type composer struct {
	draft  []rune
	cursor int
	killed string
	goal   int
}

func (c composer) text() string { return string(c.draft) }

func (c *composer) replace(text string) {
	*c = composer{}
	c.edit(keyEvent{kind: insert, text: text})
}

func isJoiner(r rune) bool { return r == '\u200c' || r == '\u200d' }

func (c *composer) edit(key keyEvent) {
	c.goal = 0
	switch key.kind {
	case insert:
		var add []rune
		for _, r := range key.text {
			if len(add)+len(c.draft) == maxDraftRunes {
				break
			}
			if r == '\t' {
				r = ' '
			}
			if r == '\n' || unicode.IsPrint(r) || isJoiner(r) {
				add = append(add, r)
			}
		}
		c.draft = slices.Insert(c.draft, c.cursor, add...)
		c.cursor += len(add)
		c.alignCursor()
	case backspace:
		prev, _ := c.adjacent()
		c.draft = slices.Delete(c.draft, prev, c.cursor)
		c.cursor = prev
		c.alignCursor()
	case deleteForward:
		_, next := c.adjacent()
		c.draft = slices.Delete(c.draft, c.cursor, next)
		c.alignCursor()
	case moveLeft:
		c.cursor, _ = c.adjacent()
	case moveRight:
		_, c.cursor = c.adjacent()
	case moveHome:
		c.cursor, _ = c.line()
	case moveEnd:
		_, c.cursor = c.line()
	case clearLine:
		start, _ := c.line()
		c.kill(start, c.cursor)
	case killEnd:
		_, end := c.line()
		if end == c.cursor && end < len(c.draft) {
			end++
		}
		c.kill(c.cursor, end)
	case killWord:
		c.kill(c.previousWord(), c.cursor)
	case yank:
		c.edit(keyEvent{kind: insert, text: c.killed})
	case wordLeft:
		c.cursor = c.previousWord()
		c.alignCursor()
	case wordRight:
		for c.cursor < len(c.draft) && unicode.IsSpace(c.draft[c.cursor]) {
			c.cursor++
		}
		for c.cursor < len(c.draft) && !unicode.IsSpace(c.draft[c.cursor]) {
			c.cursor++
		}
		c.alignCursor()
	}
}

func (c *composer) kill(start, end int) {
	if start == end {
		return
	}
	c.killed = string(c.draft[start:end])
	c.draft = slices.Delete(c.draft, start, end)
	c.cursor = start
	c.alignCursor()
}

func (c composer) previousWord() int {
	pos := c.cursor
	for pos > 0 && unicode.IsSpace(c.draft[pos-1]) {
		pos--
	}
	for pos > 0 && !unicode.IsSpace(c.draft[pos-1]) {
		pos--
	}
	return pos
}

func (c *composer) alignCursor() {
	if c.cursor == 0 || c.cursor == len(c.draft) {
		return
	}
	pos := 0
	graphemes := uniseg.NewGraphemes(c.text())
	for pos < c.cursor && graphemes.Next() {
		pos += utf8.RuneCountInString(graphemes.Str())
	}
	c.cursor = pos
}

func (c composer) adjacent() (prev, next int) {
	pos := 0
	next = len(c.draft)
	graphemes := uniseg.NewGraphemes(c.text())
	for graphemes.Next() {
		end := pos + utf8.RuneCountInString(graphemes.Str())
		if c.cursor <= end && c.cursor > pos {
			prev = pos
		}
		if end > c.cursor {
			return prev, end
		}
		pos = end
	}
	return prev, next
}

func (c composer) line() (start, end int) {
	start, end = c.cursor, c.cursor
	for start > 0 && c.draft[start-1] != '\n' {
		start--
	}
	for end < len(c.draft) && c.draft[end] != '\n' {
		end++
	}
	return start, end
}

// 用渲染时的折行和字素宽度移动；抵达首尾行后由调用方处理历史。
func (c *composer) vertical(direction keyKind, width int) bool {
	if width <= 0 {
		width = maxDraftRunes*2 + 1
	}
	rows := c.rows(width)
	i := rows.row + 1
	if direction == moveUp {
		i = rows.row - 1
	}
	if i < 0 || i >= len(rows.text) {
		return false
	}
	if c.goal == 0 {
		c.goal = rows.column + 1
	}
	col := c.goal - 1
	c.cursor = rows.starts[i]
	g := uniseg.NewGraphemes(rows.text[i])
	for g.Next() && g.Width() <= col {
		end := c.cursor + utf8.RuneCountInString(g.Str())
		if i+1 < len(rows.starts) && end == rows.starts[i+1] {
			break // 软换行的行尾光标在下一行开头。
		}
		col -= g.Width()
		c.cursor = end
	}
	return true
}

type inputRows struct {
	text        []string
	starts      []int
	row, column int
}

func (c composer) layout(width, height int) inputRows {
	rows := c.rows(width)
	start := max(0, min(rows.row-height/2, len(rows.text)-height))
	end := min(start+height, len(rows.text))
	rows.text, rows.starts = rows.text[start:end], rows.starts[start:end]
	rows.row -= start
	return rows
}

func (c composer) rows(width int) inputRows {
	var rows inputRows
	var line strings.Builder
	var used, pos int
	graphemes := uniseg.NewGraphemes(c.text())
	advance := func() {
		rows.text = append(rows.text, line.String())
		line.Reset()
		used = 0
	}
	rows.starts = append(rows.starts, 0)
	for graphemes.Next() {
		part, cells := graphemes.Str(), graphemes.Width()
		if part != "\n" && used > 0 && used+cells > width {
			advance()
			rows.starts = append(rows.starts, pos)
		}
		if pos == c.cursor {
			rows.row, rows.column = len(rows.text), used
		}
		pos += utf8.RuneCountInString(part)
		if part == "\n" {
			advance()
			rows.starts = append(rows.starts, pos)
		} else {
			line.WriteString(part)
			used += cells
		}
	}
	if used == width {
		advance()
		rows.starts = append(rows.starts, pos)
	}
	if pos == c.cursor {
		rows.row, rows.column = len(rows.text), used
	}
	advance()
	return rows
}
