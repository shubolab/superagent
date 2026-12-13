package tui

import (
	"strings"
	"time"

	sdk "github.com/shubolab/superagent"
)

type permissionMode uint8

const (
	manual permissionMode = iota
	acceptEdits
	planOnly
	bypass
)

func (a *app) coding() bool {
	for _, tool := range a.cfg.Request.Tools {
		if tool == "edit" || tool == "command" {
			return a.cfg.Approvals != nil
		}
	}
	return false
}

func (a *app) initialPermission() permissionMode {
	if a.coding() {
		switch a.cfg.PermissionMode {
		case "accept_edits":
			return acceptEdits
		case "plan":
			return planOnly
		}
	}
	return manual
}

func (a *app) cycleMode() {
	v := a.views[a.selected]
	if !a.coding() {
		v.notice = "当前未启用编程模式"
		return
	}
	switch v.permission {
	case manual:
		v.permission = acceptEdits
	case acceptEdits:
		v.permission = planOnly
	default:
		v.permission = manual
	}
	v.notice = ""
	if v.permission == planOnly {
		v.allowedCommands = nil
		if v.op != nil {
			v.op.gitOnce = nil
		}
	}
}

func (a *app) approvalView(p *Approval) *view {
	for _, v := range a.views {
		if v.op != nil && v.op.id == p.RunID && p.RunID != "" {
			return v
		}
	}
	return nil
}

func (p *Approval) editsFile() bool {
	return p.Tool == "edit" || p.Tool == "patch" || p.Tool == "create"
}

func (a *app) rememberApproval(p *Approval) {
	v := a.approvalView(p)
	if v == nil || v.permission == planOnly || len(p.Commands) > 0 {
		return
	}
	if p.editsFile() {
		v.permission = acceptEdits
		return
	}
	if v.allowedCommands == nil {
		v.allowedCommands = make(map[string]bool)
	}
	v.allowedCommands[p.commandKey()] = true
}

// 命令授权仅在当前终端的原会话生效，按工具、工作区和完整命令匹配。
func (p *Approval) commandKey() string {
	// 单项审批首行和批次中每项均使用 FormatArgv，说明文字不参与匹配。
	cmd, _, _ := strings.Cut(p.Detail, "\n")
	return commandKey(p.Tool, p.Workspace, cmd)
}

func commandKey(tool sdk.ToolRef, workspace, command string) string {
	return string(tool) + "\x00" + workspace + "\x00" + command
}

// 仅匹配显式授权的内置 Git 工具，普通命令不能复用。授权按本轮、工作区和工具各消耗一次。
func (op *operation) takeGit(tool sdk.ToolRef, workspace string) bool {
	if op == nil || workspace == "" || op.gitOnce[tool] != workspace {
		return false
	}
	delete(op.gitOnce, tool)
	return true
}

// 已授权的条目沿用原选择。混合批次仍等待确认，Esc 会拒绝整批。
func (p *Approval) filterCommands(v *view) bool {
	if len(p.CommandTools) != len(p.Commands) {
		return false
	}
	var ask []string
	for i, cmd := range p.Commands {
		if !v.allowedCommands[commandKey(p.CommandTools[i], p.Workspace, cmd)] && !v.op.takeGit(p.CommandTools[i], p.Workspace) {
			p.pending = append(p.pending, i)
			ask = append(ask, cmd)
		}
	}
	p.Commands = ask
	return len(ask) == 0
}

func (a *app) requestApproval(p Approval) {
	v := a.approvalView(&p)
	allow := false
	if v != nil && v.permission != planOnly {
		v.op.previewEdit(p)
		switch {
		case v.permission == bypass:
			allow = true
		case len(p.Commands) > 0:
			allow = p.filterCommands(v)
		case p.editsFile():
			allow = v.permission == acceptEdits
		default:
			allow = v.allowedCommands[p.commandKey()] || v.op.takeGit(p.Tool, p.Workspace)
		}
		if !allow {
			if len(a.approvals) == 0 {
				a.confirmBypass = false
			}
			v.op.pausedAt = time.Now()
			a.approvals = append(a.approvals, p)
			return
		}
	}
	select {
	case p.Reply <- allow:
	case <-p.Done:
	}
}

// 只有当前会话已完整展示的操作能从审批框切换模式。
func (a *app) canBypass(p *Approval) bool {
	return p.shown && a.coding() && a.cfg.Workspace != "" && a.approvalView(p) == a.views[a.selected]
}

func (a *app) bypassKey(key keyEvent) {
	p := a.pendingApproval()
	if !a.confirmBypass || key.pasted {
		return
	}
	if key.kind == cancelRun || key.kind == interrupt || key.kind == quit || key.kind == submit ||
		(key.kind == insert && (key.text == "n" || key.text == "N")) {
		a.confirmBypass = false
		return
	}
	if !a.bypassShown || key.kind != insert || (key.text != "y" && key.text != "Y") {
		return
	}
	a.confirmBypass = false
	v := a.views[a.selected]
	if p != nil {
		if !a.canBypass(p) {
			return
		}
		// 保留本批次的勾选，未经选择的命令仍然拒绝。
		if !a.replyApproval(p, true) {
			return
		}
	}
	v.permission = bypass
	v.notice = ""
	v.allowedCommands = nil
	if v.op != nil {
		v.op.gitOnce = nil
	}
}

func (a *app) drawBypass(rows, width int, p *Approval, write func(...segment)) {
	question := "仅当前会话生效。按 Shift+Tab 恢复手动审批。"
	if p != nil {
		question = "同时允许当前操作，保留批量命令的勾选。按 Shift+Tab 恢复手动审批。"
	}
	var lines []segment
	add := func(text string, c tone) {
		for _, line := range wrapCells(text, width-4) {
			lines = append(lines, segment{"  " + line, c})
		}
	}
	add("开启 Bypass 免审批模式？", failureTone)
	add("工作区 · "+plain(a.cfg.Workspace), mutedTone)
	lines = append(lines, segment{})
	add("文件修改、Git 和命令将直接执行，输出可能发送给模型。", normalTone)
	add("命令没有沙箱，可访问工作区外的文件。", normalTone)
	add(question, normalTone)
	lines = append(lines, segment{})
	add("Y 开启 · Enter / Esc 取消", activeTone)
	a.bypassShown = len(lines)+1 <= rows
	if !a.bypassShown {
		lines = []segment{{"  请扩大窗口", noticeTone}, {"  Esc 取消", mutedTone}}
	}
	for i := 0; i < rows-1-len(lines); i++ {
		write()
	}
	write(segment{strings.Repeat("─", width), failureTone})
	for _, line := range lines {
		write(line)
	}
}
