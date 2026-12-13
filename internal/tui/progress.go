package tui

import (
	"fmt"
	"time"

	"github.com/rivo/uniseg"
	sdk "github.com/shubolab/superagent"
)

// 简称只作操作说明，审批始终展示完整参数，权限按原始命令核对。
func commandPurpose(tool sdk.ToolRef, command string) string {
	switch tool {
	case "git_diff":
		return "查看工作区中尚未暂存的改动"
	case "git_status":
		return "查看工作区状态"
	case "command":
		switch command {
		case "go test ./...":
			return "运行当前目录及子包的 Go 测试"
		case "go test":
			return "运行当前包的 Go 测试"
		case "go vet ./...":
			return "检查当前目录及子包的 Go 代码"
		case "git diff":
			return "查看工作区中尚未暂存的改动"
		case "git diff --cached", "git diff --staged":
			return "查看已暂存的改动"
		case "git status", "git status --short":
			return "查看工作区状态"
		}
	}
	return ""
}

// 终端上的计时排除等待审批的时段。恢复的运行没有原始起点，不能推测时长。
func (op *operation) resumeClock() {
	if !op.pausedAt.IsZero() {
		now := time.Now()
		op.paused += now.Sub(op.pausedAt)
		op.pausedAt = time.Time{}
		if op.lastEvent == sdk.EventToolDispatched {
			op.toolAt = now
		}
	}
}

func (op *operation) elapsed(now time.Time) time.Duration {
	if op.started.IsZero() {
		return 0
	}
	if !op.pausedAt.IsZero() {
		now = op.pausedAt
	}
	return max(0, now.Sub(op.started)-op.paused).Truncate(time.Second)
}

func (op *operation) activity(status string, width int, now time.Time) string {
	if op.cancelRequested {
		return "正在取消…"
	}
	if op.interrupted {
		return "等待运行结果…"
	}
	if !op.pausedAt.IsZero() {
		return "等待审批…"
	}
	if status != "" && status != "运行中" && status != "恢复中" {
		return status + "…"
	}
	label := "等待模型响应…"
	duration := op.elapsed(now)
	switch op.lastEvent {
	case sdk.EventTextDelta:
		label = "正在回复…"
	case sdk.EventMessageCompleted:
		label = "准备下一步…"
	case sdk.EventToolDispatched:
		label = "正在处理工具请求…"
		for _, entry := range op.preview {
			t := entry.tool
			if t.CallID == "" || entry.pending || t.Status != "" {
				continue
			}
			target := plain(t.Target)
			label = commandPurpose(t.Tool, target)
			if label == "" {
				label = toolName(t.Tool)
				if target != "" {
					label += "(" + target + ")"
				}
			}
			label += "…"
			break
		}
		if !op.toolAt.IsZero() {
			duration = now.Sub(op.toolAt).Truncate(time.Second)
		}
	case sdk.EventRunFinished:
		label = "正在保存…"
	}
	if duration > 0 {
		tail := " · " + duration.String()
		return fitCells(label, max(1, width-uniseg.StringWidth(tail))) + tail
	}
	return label
}

func (op *operation) summary(now time.Time) string {
	if op.terminal == nil || op.terminal.Outcome != sdk.Succeeded || op.started.IsZero() {
		return ""
	}
	count := 0
	for _, b := range op.final {
		if b.kind == toolBlock {
			count++
		}
	}
	if count == 0 {
		return ""
	}
	duration := op.elapsed(now)
	elapsed := duration.String()
	if duration == 0 {
		elapsed = "不到 1 秒"
	}
	return fmt.Sprintf("已完成 · %s · %d 次工具调用", elapsed, count)
}
