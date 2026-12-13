package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	sdk "github.com/shubolab/superagent"
)

// The reference and RunID are taken from the same confirmed tool result.
type toolOutput struct {
	run   sdk.RunID
	ref   sdk.ArtifactRef
	label string
}

type outputReader struct {
	items    []*toolOutput
	selected int
	cancel   context.CancelFunc
	loading  bool
	content  string
	err      error
	width    int
	lines    []string
	scroll   viewport
}

type outputReply struct {
	reader  *outputReader
	content string
	err     error
}

func (v *view) outputs() []*toolOutput {
	var items []*toolOutput
	for _, b := range v.history {
		if b.output != nil {
			items = append(items, b.output)
		}
	}
	if v.op != nil {
		for _, b := range v.op.final {
			if b.output != nil {
				items = append(items, b.output)
			}
		}
	}
	return items
}

func (a *app) outputKey(v *view, key keyKind) {
	var items []*toolOutput
	selected := 0
	if reader := v.reader; reader != nil {
		items = reader.items
		switch key {
		case cancelRun, showOutput:
			reader.cancel()
			v.reader = nil
			return
		case moveLeft:
			selected = max(0, reader.selected-1)
		case moveRight:
			selected = min(len(items)-1, reader.selected+1)
		case pageUp, pageDown, followLatest:
			if !reader.loading {
				reader.scroll.move(key)
			}
			return
		default:
			return
		}
		if selected == reader.selected {
			return
		}
		reader.cancel()
	} else {
		items = v.outputs()
		if len(items) == 0 {
			v.notice = "当前对话没有已载入的工具产物"
			return
		}
		selected = len(items) - 1
	}
	ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
	reader := &outputReader{items: items, selected: selected, cancel: cancel, loading: true, scroll: viewport{pinned: true}}
	v.reader = reader
	item := items[selected]
	target := target{index: a.selected, id: item.run}
	go func() {
		defer cancel()
		content, err := readOutput(ctx, a.cfg.Client.Run(item.run), item.ref)
		a.post(target, outputReply{reader, content, err})
	}()
}

func readOutput(ctx context.Context, run *sdk.Run, ref sdk.ArtifactRef) (string, error) {
	var data strings.Builder
	for offset := uint64(0); ; {
		page, err := run.ReadArtifact(ctx, ref, offset, 32<<10)
		if err != nil {
			return "", err
		}
		if page.NextOffset != offset+uint64(len(page.Content)) || page.NextOffset > ref.SizeBytes ||
			page.EOF != (page.NextOffset == ref.SizeBytes) || (!page.EOF && page.NextOffset == offset) {
			return "", sdk.ErrArtifactUnavailable
		}
		data.Write(page.Content)
		if page.EOF {
			return data.String(), nil
		}
		offset = page.NextOffset
	}
}

func (r *outputReader) render(rows, width int, write func(...segment)) {
	item := r.items[r.selected]
	write(segment{strings.Repeat("▔", width), borderTone})
	write(segment{"  完整输出", brandTone}, segment{fmt.Sprintf("  %d/%d · %s", r.selected+1, len(r.items), plain(item.label)), mutedTone})
	write()
	if r.loading {
		r.lines = []string{"正在读取…"}
	} else if r.err != nil {
		r.lines = []string{"完整输出不可用，产物可能已过期。"}
	} else if r.width != width {
		r.width, r.lines = width, nil
		for line := range strings.SplitSeq(r.content, "\n") {
			r.lines = append(r.lines, wrapCells(plain(line), width-2)...)
		}
	}
	first, end := r.scroll.visible(len(r.lines), rows-6)
	for _, line := range r.lines[first:end] {
		write(segment{"  " + line, normalTone})
	}
	for range rows - 6 - (end - first) {
		write()
	}
	write()
	write(segment{fmt.Sprintf("  %d/%d · Esc 返回 · PgUp/PgDn 翻页 · ← → 切换输出", end, len(r.lines)), mutedTone})
}
