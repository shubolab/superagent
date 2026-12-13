package environment

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

type editApprovalKey struct{}

// EditApprovalLines 返回仅用于本地审批的带行号改动，无法完整展示时由调用方使用原始修改详情。
func EditApprovalLines(ctx context.Context) []string {
	lines, _ := ctx.Value(editApprovalKey{}).([]string)
	return lines
}

// 使用已核对的替换位置扩展到整行，避免字符串替换时只显示一个运算符。
func editApprovalLines(src string, pos, line int, change replacement) []string {
	start := strings.LastIndexByte(src[:pos], '\n') + 1
	end := pos + len(change.Old)
	next := func(i int) int {
		if n := strings.IndexByte(src[i:], '\n'); n >= 0 {
			return i + n + 1
		}
		return len(src)
	}
	// 两侧都正好位于行首时，下一行完整保留在上下文中。
	if !strings.HasSuffix(change.Old, "\n") || !(strings.HasSuffix(change.New, "\n") || change.New == "" && start == pos) {
		end = next(end)
	}
	left, right, first := start, end, line
	for range 3 {
		if left > 0 {
			left = strings.LastIndexByte(src[:left-1], '\n') + 1
			first--
		}
		right = next(right)
	}
	// 过大或缩进变化被 Tab 展开掩盖时，退回逐字转义的原始审批内容。
	if right-left+len(change.New) > pageBytes || strings.Count(src[left:right], "\n")+strings.Count(change.New, "\n") > 100 {
		return nil
	}
	old := src[start:end]
	updated := src[start:pos] + change.New + src[pos+len(change.Old):end]
	if strings.ReplaceAll(old, "\t", "  ") == strings.ReplaceAll(updated, "\t", "  ") {
		return nil
	}
	var lines []string
	add := func(mark string, number int, text string) int {
		for row := range strings.SplitAfterSeq(text, "\n") {
			if row == "" {
				continue
			}
			raw, newline := strings.CutSuffix(row, "\n")
			content := strings.TrimLeft(raw, "\t")
			body := strings.Repeat("  ", len(raw)-len(content)) + content
			if strings.HasSuffix(body, " ") || strings.IndexFunc(body, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
				body = strconv.Quote(raw)
			}
			if !newline {
				body += " 〔末尾无换行〕"
			}
			lines = append(lines, fmt.Sprintf("%s%3d %s", mark, number, body))
			number++
		}
		return number
	}
	add("  ", first, src[left:start])
	add("- ", line, old)
	after := add("+ ", line, updated)
	add("  ", after, src[end:right])
	return lines
}
