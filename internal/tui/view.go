package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	sdk "github.com/shubolab/superagent"
)

const maxPreviewBytes = 16 << 10
const maxPreviewEntries = 100

type activityEntry struct {
	step    uint32
	text    []byte
	tool    sdk.ToolEvent
	pending bool
	changes []segment
}

// 审批里已经展示的文件内容只留在当前终端。收到相同调用的成功回执后才能展示修改。
func (op *operation) previewEdit(p Approval) {
	if p.RunID != op.id || p.CallID == "" || !p.editsFile() || len(op.editPreviews) >= maxPreviewEntries {
		return
	}
	if op.editPreviews == nil {
		op.editPreviews = make(map[sdk.CallID][]segment)
	}
	op.editPreviews[p.CallID] = compactEdit(p.Detail, true)
}

func (op *operation) observe(event sdk.Event) {
	// Observe replays the retained suffix. Never join fragments across an evicted event.
	if event.Seq <= op.seq {
		return
	}
	if event.Seq > op.seq+1 {
		op.missing += event.Seq - op.seq - 1
		op.preview, op.previewBytes, op.truncated = nil, 0, false
		op.editPreviews = nil
	}
	op.seq = event.Seq
	op.lastEvent = event.Kind
	if event.Kind == sdk.EventToolDispatched {
		op.toolAt = time.Now()
	}
	switch event.Kind {
	case sdk.EventTextDelta:
		op.updatePreview(event.Step, event.TextDelta, false)
	case sdk.EventMessageCompleted:
		if event.Message != nil {
			op.updatePreview(event.Step, event.Message.Text, true)
			for _, call := range event.Message.Calls {
				op.updateTool(event.Step, call, true)
			}
		}
	case sdk.EventToolDispatched, sdk.EventToolCompleted:
		if event.Tool != nil && (event.Kind == sdk.EventToolDispatched || event.Tool.Status != "") {
			op.updateTool(event.Step, *event.Tool, false)
		}
	}
}

func (op *operation) updatePreview(step uint32, text string, replace bool) {
	index := slices.IndexFunc(op.preview, func(p activityEntry) bool { return p.tool.CallID == "" && p.step == step })
	if index == -1 {
		if text == "" {
			return
		}
		if len(op.preview) >= maxPreviewEntries {
			op.truncated = true
			return
		}
		index = len(op.preview)
		op.preview = append(op.preview, activityEntry{step: step})
	}
	entry := &op.preview[index]
	if replace {
		op.previewBytes -= len(entry.text)
		entry.text = entry.text[:0]
	}
	part := prefix(text, maxPreviewBytes-op.previewBytes)
	op.truncated = op.truncated || len(part) != len(text)
	entry.text = append(entry.text, part...)
	op.previewBytes += len(part)
}

func (op *operation) updateTool(step uint32, tool sdk.ToolEvent, pending bool) {
	if tool.CallID == "" {
		return
	}
	index := slices.IndexFunc(op.preview, func(entry activityEntry) bool {
		return entry.step == step && entry.tool.CallID == tool.CallID
	})
	if index < 0 {
		if len(op.preview) >= maxPreviewEntries {
			op.truncated = true
			return
		}
		index = len(op.preview)
		op.preview = append(op.preview, activityEntry{step: step})
	}
	entry := &op.preview[index]
	if tool.Target == "" && entry.tool.Tool == tool.Tool {
		tool.Target = entry.tool.Target
	}
	entry.tool, entry.pending = tool, pending
	if !pending && tool.Status != "" {
		if tool.Status == sdk.ToolStatusSucceeded && (tool.Tool == "edit" || tool.Tool == "patch" || tool.Tool == "create") && tool.Preview != "" && tool.Preview != "内容没有变化" {
			entry.changes = op.editPreviews[tool.CallID]
		}
		delete(op.editPreviews, tool.CallID)
	}
}

// A block keeps the origin separate from untrusted text, including embedded newlines.
type blockKind uint8

const (
	userBlock blockKind = iota
	assistantBlock
	toolBlock
	noticeBlock
	errorBlock
	infoBlock
)

type block struct {
	kind    blockKind
	text    string
	tool    sdk.ToolRef
	mark    tone
	status  string
	preview string
	folded  string
	changes []segment
	detail  []segment
	output  *toolOutput
}

func turnBlocks(messages []sdk.Message, outcome sdk.RunOutcome, stop *sdk.StopDetail) []block {
	var blocks []block
	var calls []sdk.ModelToolCall
	for _, message := range messages {
		switch {
		case message.User != nil:
			calls = nil
			blocks = append(blocks, block{kind: userBlock, text: message.User.Text})
		case message.Assistant != nil:
			calls = message.Assistant.ToolCalls
			if message.Assistant.Text != "" {
				blocks = append(blocks, block{kind: assistantBlock, text: message.Assistant.Text})
			}
		case message.Tool != nil:
			if len(calls) > 0 && calls[0].CallID == message.Tool.Result.CallID && calls[0].Tool == message.Tool.Tool {
				blocks = append(blocks, toolBlockFor(calls[0], *message.Tool))
				calls = calls[1:]
			} else {
				calls = nil
			}
		}
	}
	if outcome != sdk.Succeeded {
		kind := noticeBlock
		if outcome == sdk.Failed {
			kind = errorBlock
		}
		blocks = append(blocks, block{kind: kind, text: "Run · " + stopLabel(outcome, stop)})
	}
	return blocks
}

func (op *operation) blocks() []block {
	if op.terminal != nil {
		return op.final
	}
	var blocks []block
	if op.input != "" {
		blocks = append(blocks, block{kind: userBlock, text: op.input})
	}
	for _, entry := range op.preview {
		if entry.tool.CallID != "" {
			b := toolEventBlock(entry.tool, entry.pending)
			b.changes = entry.changes
			blocks = append(blocks, b)
		} else if len(entry.text) > 0 {
			blocks = append(blocks, block{kind: assistantBlock, text: string(entry.text)})
		}
	}
	if op.truncated {
		blocks = append(blocks, block{kind: infoBlock, text: "预览已截断，结束后可查看完整回复"})
	}
	if op.missing > 0 {
		blocks = append(blocks, block{kind: noticeBlock, text: fmt.Sprintf("观察缺口 · 缺少 %d 条事件，已重置预览，等待完整结果", op.missing)})
	}
	if op.interrupted {
		blocks = append(blocks, block{kind: infoBlock, text: "观察中断，等待结果 · Ctrl+L 重连"})
	} else if op.reconnecting {
		blocks = append(blocks, block{kind: infoBlock, text: "正在重新连接观察流…"})
	}
	if (op.recovered || op.unknown || !op.waiting && op.run != nil) && op.id != "" {
		blocks = append(blocks, block{kind: infoBlock, text: "RunID " + string(op.id)})
	}
	return blocks
}

func plain(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) && !isJoiner(r) {
			return ' '
		}
		return r
	}, text)
}

func prefix(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}
