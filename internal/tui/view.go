package tui

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	sdk "github.com/shubolab/superagent"
)

const maxPreviewBytes = 16 << 10
const maxViewLines = 100
const maxHistoryLines = 600

type activityEntry struct {
	step uint32
	text string
	tool sdk.ToolEvent
}

func (op *operation) observe(event sdk.Event) {
	switch event.Kind {
	case sdk.EventTextDelta:
		op.updatePreview(event.Step, event.TextDelta, false)
	case sdk.EventMessageCompleted:
		if event.Message != nil {
			op.updatePreview(event.Step, event.Message.Text, true)
		}
	case sdk.EventToolDispatched, sdk.EventToolCompleted:
		if event.Tool != nil && (event.Kind == sdk.EventToolDispatched || event.Tool.Status != "") {
			op.updateTool(*event.Tool)
		}
	}
}

func (op *operation) updatePreview(step uint32, text string, replace bool) {
	index := slices.IndexFunc(op.preview, func(p activityEntry) bool { return p.tool.CallID == "" && p.step == step })
	if index == -1 {
		if len(op.preview) >= maxViewLines {
			op.truncated = true
			return
		}
		index = len(op.preview)
		op.preview = append(op.preview, activityEntry{step: step})
	}
	entry := &op.preview[index]
	if replace {
		op.previewBytes -= len(entry.text)
		entry.text = ""
	}
	part := prefix(text, maxPreviewBytes-op.previewBytes)
	op.truncated = op.truncated || len(part) != len(text)
	entry.text += part
	op.previewBytes += len(part)
}

func (op *operation) updateTool(tool sdk.ToolEvent) {
	if tool.CallID == "" {
		return
	}
	index := slices.IndexFunc(op.preview, func(entry activityEntry) bool { return entry.tool.CallID == tool.CallID })
	if index >= 0 {
		op.preview[index].tool = tool
	} else if len(op.preview) < maxViewLines {
		op.preview = append(op.preview, activityEntry{tool: tool})
	} else {
		op.truncated = true
	}
}

func messageLines(messages []sdk.Message) []string {
	var result []string
	var calls []sdk.ModelToolCall
	for _, message := range messages {
		switch {
		case message.User != nil:
			calls = nil
			result = historyTail(result, labeledLines("你", message.User.Text))
		case message.Assistant != nil:
			calls = message.Assistant.ToolCalls
			if message.Assistant.Text != "" {
				result = historyTail(result, labeledLines("助手", message.Assistant.Text))
			}
		case message.Tool != nil:
			if len(calls) > 0 && calls[0].CallID == message.Tool.Result.CallID && calls[0].Tool == message.Tool.Tool {
				result = historyTail(result, toolResultLines(calls[0], *message.Tool))
				calls = calls[1:]
			} else {
				calls = nil
			}
		}
	}
	return result
}

func labeledLines(label, text string) []string {
	text = prefix(text, maxPreviewBytes)
	split := strings.Split(label+" · "+text, "\n")
	start := max(0, len(split)-maxViewLines)
	lines := make([]string, 0, len(split)-start)
	for _, line := range split[start:] {
		lines = append(lines, plain(line))
	}
	return lines
}

func historyTail(history, delta []string) []string {
	keep := max(0, maxHistoryLines-len(delta))
	return slices.Concat(history[max(0, len(history)-keep):], delta[max(0, len(delta)-maxHistoryLines):])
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
