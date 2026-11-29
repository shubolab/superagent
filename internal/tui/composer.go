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
}

func (c composer) text() string { return string(c.draft) }

func (c *composer) replace(text string) {
	*c = composer{}
	c.edit(keyEvent{kind: insert, text: text})
}

func isJoiner(r rune) bool { return r == '\u200c' || r == '\u200d' }

func (c *composer) edit(key keyEvent) {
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
		c.draft = slices.Delete(c.draft, start, c.cursor)
		c.cursor = start
	case moveUp, moveDown:
		c.vertical(key.kind)
	}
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

func (c *composer) vertical(direction keyKind) {
	start, end := c.line()
	column := uniseg.StringWidth(string(c.draft[start:c.cursor]))
	if direction == moveUp && start > 0 {
		c.cursor = start - 1
	} else if direction == moveDown && end < len(c.draft) {
		c.cursor = end + 1
	} else {
		return
	}
	start, end = c.line()
	c.cursor = start
	graphemes := uniseg.NewGraphemes(string(c.draft[start:end]))
	for graphemes.Next() && graphemes.Width() <= column {
		column -= graphemes.Width()
		c.cursor += utf8.RuneCountInString(graphemes.Str())
	}
}

type inputRows struct {
	text        []string
	row, column int
}

func (c composer) layout(width, height int) inputRows {
	var rows []string
	var line strings.Builder
	var row, column, used, pos int
	graphemes := uniseg.NewGraphemes(c.text())
	advance := func() {
		rows = append(rows, line.String())
		line.Reset()
		used = 0
	}
	for graphemes.Next() {
		part, cells := graphemes.Str(), graphemes.Width()
		if part != "\n" && used > 0 && used+cells > width {
			advance()
		}
		if pos == c.cursor {
			row, column = len(rows), used
		}
		if part == "\n" {
			advance()
		} else {
			line.WriteString(part)
			used += cells
		}
		pos += utf8.RuneCountInString(part)
	}
	if pos == c.cursor {
		if used == width {
			advance()
		}
		row, column = len(rows), used
	}
	advance()
	start := max(0, min(row-height/2, len(rows)-height))
	return inputRows{rows[start:min(start+height, len(rows))], row - start, column}
}
