package tui

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	sdk "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/internal/environment"
)

var codingLabels = map[sdk.ToolRef]string{
	"read": "Read", "list": "LS", "glob": "Glob", "grep": "Grep",
	"edit": "Update", "create": "Write", "patch": "Update",
	"command": "Bash", "git_status": "GitStatus", "git_diff": "GitDiff",
}

func toolName(tool sdk.ToolRef) string {
	if name := codingLabels[tool]; name != "" {
		return name
	}
	if tool == "search" {
		return "Search"
	}
	return toolText(string(tool), 64)
}

func toolEventBlock(event sdk.ToolEvent, pending bool) block {
	b := block{kind: toolBlock, tool: event.Tool, text: toolText(event.Target, 512), preview: event.Preview}
	var receipt string
	switch event.Tool {
	case "command", "git_status", "git_diff":
		receipt, b.preview = commandReceipt(event.Preview)
		receipt, b.folded, _ = strings.Cut(receipt, " · ")
	}
	switch {
	case pending:
		b.mark, b.status = mutedTone, "待执行"
	case event.Status == "":
		b.mark, b.status = normalTone, "执行中…"
		if event.Tool == "search" {
			b.status = "搜索中…"
		}
	case event.Status == sdk.ToolStatusSucceeded:
		b.mark = toolTone
		if b.preview == "" {
			switch {
			case event.Tool == "search":
				b.preview = "已结束 · 待确认"
			case receipt != "":
				b.preview = "（无输出）"
			default:
				b.preview = "已完成"
			}
		}
	case event.Status == sdk.ToolStatusRejected || event.Status == sdk.ToolStatusFailed && event.Code == "approval_denied":
		b.mark, b.status = noticeTone, "已拒绝"
		if event.Code != "approval_denied" {
			b.status = "未执行" + toolReason(event.Code)
			if event.Code == "invalid_arguments" && (event.Tool == "edit" || event.Tool == "patch" || event.Tool == "create") {
				b.status = "未执行 · 编辑参数无效，本次未写入文件"
			}
		}
	case event.Status == sdk.ToolStatusFailed:
		b.mark, b.status = failureTone, "已失败"+toolReason(event.Code)
		if receipt != "" {
			b.status += " · " + toolText(receipt, 96)
		}
	case event.Status == sdk.ToolStatusCancelled:
		b.mark, b.status = noticeTone, "已取消"+toolReason(event.Code)
	default:
		b.mark, b.status = noticeTone, "待核对"
	}
	return b
}

func commandReceipt(content string) (string, string) {
	header, body, _ := strings.Cut(content, "\n")
	if strings.HasPrefix(header, "exit=") && strings.Contains(header, " elapsed=") {
		return header, body
	}
	return "", content
}

type replacement struct{ Old, New string }

func editLines(edits []replacement) []segment {
	var lines []segment
	add := func(mark, text string, color tone) {
		if text != "" {
			for line := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
				lines = append(lines, segment{mark + line, color})
			}
		}
	}
	for _, edit := range edits {
		add("- ", edit.Old, diffRemovedTone)
		add("+ ", edit.New, diffAddedTone)
	}
	return lines
}

func foldNote(note string, live bool) segment {
	hint := " · Ctrl+O 展开"
	if live {
		hint = " · 本轮结束后按 Ctrl+O 展开"
	}
	return segment{"… " + note + hint, mutedTone}
}

// 只解码本机文件工具给出的带引号变更行，不从模型回复推断文件内容。
func compactEdit(detail string, live bool) []segment {
	if len(detail) > maxPreviewBytes || detail == "完整修改见工具参数。" {
		return []segment{foldNote("修改较长", live)}
	}
	path, body, ok := strings.Cut(detail, "\n")
	if !ok {
		return nil
	}
	if _, err := strconv.Unquote(path); err != nil {
		return nil
	}
	var lines []segment
	var old, next []string
	omitted := 0
	flush := func() {
		// 模型常在替换片段两端带上相同的多行上下文，只展示实际改变的部分。
		for len(old) > 0 && len(next) > 0 && old[0] == next[0] {
			old, next = old[1:], next[1:]
		}
		for len(old) > 0 && len(next) > 0 && old[len(old)-1] == next[len(next)-1] {
			old, next = old[:len(old)-1], next[:len(next)-1]
		}
		room := 4 - len(lines)
		removed := min(len(old), room-min(room/2, len(next)))
		added := min(len(next), room-removed)
		omitted += len(old) + len(next) - removed - added
		for _, line := range old[:removed] {
			lines = append(lines, segment{"- " + line, diffRemovedTone})
		}
		for _, line := range next[:added] {
			lines = append(lines, segment{"+ " + line, diffAddedTone})
		}
		old, next = nil, nil
	}
	for line := range strings.SplitSeq(body, "\n") {
		if line == "" || strings.HasPrefix(line, "@@ ") {
			flush()
			continue
		}
		if !strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "+ ") {
			return nil
		}
		content, err := strconv.Unquote(line[2:])
		if err != nil {
			return nil
		}
		if line[0] == '-' {
			old = append(old, content)
		} else {
			next = append(next, content)
		}
	}
	flush()
	truncated := false
	for i, part := range lines {
		text := strings.ReplaceAll(strings.TrimSuffix(part.text, "\n"), "\t", "  ")
		if len(text) > 160 {
			text = prefix(text, 157) + "…"
			truncated = true
		}
		lines[i].text = text
	}
	if omitted > 0 {
		lines = append(lines, foldNote(fmt.Sprintf("已折叠 %d 行", omitted), live))
	} else if truncated {
		lines = append(lines, foldNote("长行已截短", live))
	}
	return lines
}

func toolBlockFor(call sdk.ModelToolCall, message sdk.ToolMessage) block {
	result := message.Result
	content := ""
	if result.Completion != nil {
		content = result.Completion.Content
	}
	var args struct {
		Path, Old, New, Content string
		Argv                    []string
		Edits                   []replacement
	}
	valid := json.Unmarshal(call.Arguments, &args) == nil
	event := sdk.ToolEvent{Tool: message.Tool}
	if result.Reason != nil {
		event.Code = result.Reason.Code
	}
	switch {
	case result.State == sdk.ToolExecutionNotExecuted:
		event.Status = sdk.ToolStatusRejected
	case result.State != sdk.ToolExecutionKnown || result.Completion == nil:
		event.Status = sdk.ToolStatusUnknown
	default:
		event.Status = sdk.ToolStatus(result.Completion.Outcome)
	}
	if codingLabels[call.Tool] != "" {
		event.Target, event.Preview = environment.CodingPreview(call.Tool, call.Arguments, &result)
	} else if valid && call.Tool == "search" {
		event.Target = args.Path
		if event.Status == sdk.ToolStatusSucceeded {
			event.Preview = searchSummary(result)
		}
	}
	b := toolEventBlock(event, false)
	if valid {
		switch call.Tool {
		case "command", "git_status", "git_diff":
			if call.Tool == "command" {
				if target := environment.FormatArgv(args.Argv); target != event.Target {
					b.detail = append(b.detail, segment{target, mutedTone})
				}
			}
			header, body := commandReceipt(content)
			if header != "" && event.Status != sdk.ToolStatusFailed {
				b.detail = append(b.detail, segment{header, mutedTone})
			}
			content = body
		case "edit", "patch", "create":
			switch call.Tool {
			case "edit":
				args.Edits = []replacement{{args.Old, args.New}}
			case "create":
				args.Edits = []replacement{{New: args.Content}}
			}
			if len(args.Edits) > 0 && (result.Reason == nil || result.Reason.Code != "invalid_arguments") {
				// Show the original multiline edits once, keeping only the receipt header.
				header := "拟修改 · " + args.Path
				if result.Completion != nil && result.Completion.Outcome == sdk.ToolSucceeded {
					var changed string
					header, changed, _ = strings.Cut(content, "\n")
					if strings.HasPrefix(header, "写入 "+args.Path+" · sha256=") {
						b.changes = compactEdit(changed, false)
					}
					content = ""
				}
				b.detail = append(b.detail, segment{header, mutedTone})
				b.detail = append(b.detail, editLines(args.Edits)...)
			}
		}
	}
	if len(b.detail) == 0 && (event.Target == "" || call.Tool != "command") {
		b.detail = append(b.detail, segment{"参数 · " + string(call.Arguments), mutedTone})
	}
	if result.Reason != nil {
		reason := result.Reason.Code
		if reason == "approval_denied" {
			reason += toolReason(reason)
		}
		if result.Reason.Message != "" {
			reason += " · " + result.Reason.Message
		}
		b.detail = append(b.detail, segment{"原因 · " + reason, noticeTone})
	}
	if content != "" {
		b.detail = append(b.detail, segment{"结果 · " + content, normalTone})
	}
	if c := result.Completion; c != nil && len(c.Artifacts) > 0 {
		ref := c.Artifacts[0]
		b.output = &toolOutput{run: result.RunID, ref: ref, label: toolName(b.tool) + "(" + b.text + ")"}
		b.detail = append(b.detail, segment{fmt.Sprintf("完整输出 · %d 字节 · /output 查看", ref.SizeBytes), mutedTone})
	}
	return b
}

func searchSummary(result sdk.ToolResult) string {
	var report sdk.SearchReport
	content := result.Completion.Content
	if len(content) > maxPreviewBytes || json.Unmarshal([]byte(content), &report) != nil ||
		(report.Coverage != "complete" && report.Coverage != "partial") || report.Matches == nil ||
		result.Usage == nil || result.Usage.ScannedBytes == nil || report.ScannedBytes != *result.Usage.ScannedBytes {
		return "已完成"
	}
	var summary string
	if report.Coverage == "complete" {
		summary = fmt.Sprintf("完整 · %d 命中", len(report.Matches))
	} else {
		summary = fmt.Sprintf("部分覆盖%s · 已返回 %d 条", toolReason(report.Reason), len(report.Matches))
	}
	lines := []string{fmt.Sprintf("%s · %d 字节", summary, report.ScannedBytes)}
	for _, match := range report.Matches[:min(3, len(report.Matches))] {
		lines = append(lines, fmt.Sprintf("  第 %d 行 · %s", match.Line, toolText(match.Preview, 256)))
	}
	return strings.Join(lines, "\n")
}

func toolReason(code string) string {
	var label string
	switch code {
	case "scan_limit":
		label = "扫描上限"
	case "line_limit":
		label = "单行上限"
	case "match_limit":
		label = "命中数上限"
	case "preview_limit":
		label = "预览上限"
	case "result_limit":
		label = "回执上限"
	case "invalid_arguments":
		label = "参数无效"
	case "access_denied", "tool_not_allowed", "path_not_authorized", "read_not_authorized", "tool_not_authorized", "grant_denied":
		label = "权限拒绝"
	case "approval_denied":
		label = "审批被拒绝"
	case "command_timeout":
		label = "命令超时"
	case "artifact_output_limit":
		label = "命令输出超过限额"
	case "user_requirements_changed":
		label = "用户已补充要求"
	case "environment_busy":
		label = "读取名额已满"
	case "read_failed":
		label = "读取失败"
	}
	if label == "" {
		return ""
	}
	return " · " + label
}

func stopLabel(outcome sdk.RunOutcome, stop *sdk.StopDetail) string {
	text := outcomeLabel(outcome)
	if stop == nil {
		return text
	}
	switch outcome {
	case sdk.BudgetExceeded:
		dimension := map[sdk.StopCode]string{
			sdk.StopToolScanLimit: "扫描预算", sdk.StopToolRequestLimit: "工具次数",
			sdk.StopToolReceiptLimit: "回执字节", sdk.StopToolRawOutputLimit: "工具输出字节",
			sdk.StopModelRequestLimit: "模型次数", sdk.StopModelInputLimit: "模型输入字节",
			sdk.StopModelOutputLimit: "共享输出字节", sdk.StopContextWindowLimit: "上下文窗口",
		}[stop.Code]
		if dimension != "" {
			text += " · " + dimension
			switch {
			case stop.LimitTokens > 0:
				text += fmt.Sprintf("（%d token）", stop.LimitTokens)
			case stop.Code == sdk.StopModelRequestLimit || stop.Code == sdk.StopToolRequestLimit:
				text += fmt.Sprintf("（%d 次）", stop.LimitBytes)
			case stop.LimitBytes > 0:
				text += fmt.Sprintf("（%d 字节）", stop.LimitBytes)
			}
		}
	case sdk.Failed:
		if reason := failureLabel(stop.Code); reason != "" {
			text = reason
		} else if stop.Code != "" {
			text += " · " + toolText(string(stop.Code), 64)
		}
	case sdk.ToolOutcomeUnknown:
		if stop.CallID != "" {
			text += " [" + toolText(string(stop.CallID), 64) + "]"
		}
	}
	return text
}

func failureLabel(code sdk.StopCode) string {
	switch code {
	case sdk.StopModelInterrupted:
		return "模型请求已中断"
	case sdk.StopWorkspaceUnavailable:
		return "工作区不可用"
	case sdk.StopEnvironmentFailure, sdk.StopEnvironmentCapability:
		return "运行环境不可用"
	case sdk.StopArtifactUnavailable:
		return "工具产物不可用"
	case sdk.StopContextMeasurementUnavailable:
		return "上下文计量不可用"
	case sdk.StopContextInputChanged:
		return "上下文输入已变化"
	case sdk.StopModelPaymentRequired:
		return "模型网关拒绝请求（HTTP 402，计费问题）"
	case sdk.StopModelRateLimited:
		return "模型服务已限流"
	case sdk.StopModelOverloaded:
		return "模型服务过载"
	case sdk.StopModelRefused:
		return "模型拒绝回复"
	case sdk.StopModelPaused:
		return "模型暂停了服务端工具调用"
	case sdk.StopModelContinuationChanged:
		return "模型工具续轮的原请求已变化"
	case sdk.StopModelContextOverflow:
		return "模型上下文窗口已耗尽"
	case sdk.StopModelInputLimit:
		return "模型服务拒绝过大的请求"
	case sdk.StopModelAuthFailed:
		return "模型鉴权失败"
	case sdk.StopModelNotFound:
		return "模型不存在或当前账户不可用"
	case sdk.StopModelFailure:
		return "模型请求失败，请检查网关连接或服务状态"
	case sdk.StopModelProtocol:
		return "模型回复格式错误"
	case sdk.StopModelTruncated:
		return "模型回复提前中断"
	default:
		return ""
	}
}

func toolText(text string, limit int) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, prefix(text, limit))
}
