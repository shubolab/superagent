package environment

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/shubolab/superagent/internal/contract"
	"github.com/shubolab/superagent/internal/durable"
)

// ToolPreview 只接受开启预览的内置绑定，不能通过同名自定义工具或替换执行器获取预览。
func ToolPreview(tool contract.Tool, call contract.ModelToolCall, result *contract.ToolResult) (string, string) {
	if receipt, ok := tool.(*durable.ReceiptTool); ok && receipt.Execute == nil {
		tool = receipt.Tool
	}
	w, ok := tool.(*codingWorkspace)
	if !ok || !w.cfg.Preview {
		return "", ""
	}
	return CodingPreview(call.Tool, call.Arguments, result)
}

// FormatArgv 保留参数边界，显示空参数、空白和控制字符。
func FormatArgv(args []string) string {
	var out strings.Builder
	for i, arg := range args {
		if i > 0 {
			out.WriteByte(' ')
		}
		if arg == "" || strings.ContainsAny(arg, "\"'\\") || strings.ContainsFunc(arg, func(r rune) bool {
			return unicode.IsSpace(r) || !unicode.IsPrint(r)
		}) {
			arg = strconv.Quote(arg)
		}
		out.WriteString(arg)
	}
	return out.String()
}

// CodingPreview 为实时事件和历史消息生成相同的摘要。文件操作不展示正文、哈希和修改差异。
func CodingPreview(tool contract.ToolRef, raw json.RawMessage, result *contract.ToolResult) (target, preview string) {
	args, err := parseCoding(tool, raw)
	if err != nil {
		return "", ""
	}
	target = args.Path
	switch tool {
	case "command":
		target = FormatArgv(args.Argv)
	case "glob", "grep":
		target += " " + args.Pattern
	}
	target = previewLine(target)
	if result == nil || result.State != contract.ToolExecutionKnown || result.Completion == nil {
		return target, ""
	}
	content := result.Completion.Content
	if codingTools[tool].command && strings.HasPrefix(content, "exit=") {
		return target, commandSummary(content, result.Completion.Outcome == contract.ToolFailed)
	}
	if result.Reason != nil {
		return target, previewLine(result.Reason.Message)
	}
	if strings.HasPrefix(content, "内容超过剩余回执额度") {
		return target, "内容超过剩余回执额度"
	}
	switch tool {
	case "read":
		if _, body, ok := strings.Cut(content, "\n"); ok {
			preview = fmt.Sprintf("读取 %d 行", strings.Count(body, "\n"))
		}
	case "list", "glob", "grep":
		if content == "无结果" {
			return target, content
		}
		count := 0
		for line := range strings.SplitSeq(content, "\n") {
			if line != "" && !strings.HasPrefix(line, "继续查询 offset=") && !strings.HasSuffix(line, " 个不可读、非文本或特殊条目") {
				count++
			}
		}
		preview = fmt.Sprintf("返回 %d 条", count)
	case "create", "edit", "patch":
		if content == "内容没有变化" {
			return target, content
		}
		if tool == "create" {
			preview = fmt.Sprintf("写入 %d 字节", len(args.Content))
		} else {
			preview = fmt.Sprintf("替换 %d 处", len(args.Edits))
		}
	}
	return target, preview
}

// 命令回执首行由执行器生成。折叠数量只统计本次回执中被省略的非空行。
func commandSummary(content string, failed bool) string {
	const limit = 6
	header, body, _ := strings.Cut(content, "\n")
	var lines []string
	for line := range strings.SplitSeq(body, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return previewLine(header)
	}
	shown := lines
	if first := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, "diff --git ") }); first >= 0 && !failed {
		// 对内置 Git 工具和普通命令产生的统一差异同样处理，保留文件名及真正的增删行。
		var diff []string
		var file string
		inHunk := false
		for _, line := range lines[first:] {
			switch {
			case strings.HasPrefix(line, "diff --git "):
				inHunk = false
				file = line
			case strings.HasPrefix(line, "@@ "):
				inHunk = true
			case inHunk && (line[0] == '+' || line[0] == '-'):
				if file != "" {
					diff = append(diff, file)
					file = ""
				}
				diff = append(diff, line)
			}
		}
		if len(diff) > 0 {
			// go test && git diff 等命令还需保留前一条命令的简短结果。
			prefix := min(first, 2)
			shown = append(lines[:prefix:prefix], diff...)
		}
	} else if failed && len(lines) > limit {
		// 多包测试可能先打印很多成功记录，优先保留首个失败用例及其断言。
		start := len(lines) - limit
		for i, line := range lines {
			if strings.HasPrefix(strings.TrimSpace(line), "--- FAIL:") {
				start = min(start, i)
				break
			}
		}
		shown = lines[start:]
	}
	shown = shown[:min(len(shown), limit)]
	if n := len(lines) - len(shown); n > 0 {
		header += fmt.Sprintf(" · 已折叠 %d 行", n)
	} else {
		for _, line := range shown {
			if len(strings.TrimSpace(line)) > previewLineBytes {
				header += " · 长行已截短"
				break
			}
		}
	}
	var out strings.Builder
	out.WriteString(previewLine(header))
	for _, line := range shown {
		out.WriteByte('\n')
		out.WriteString(previewLine(line))
	}
	return out.String()
}

const previewLineBytes = 160

func previewLine(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > previewLineBytes {
		s = clipUTF8(s, previewLineBytes-len("…")) + "…"
	}
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
}
