package tui

import (
	"fmt"
	"strings"

	"github.com/rivo/uniseg"
	sdk "github.com/shubolab/superagent"
)

// Approval 只对列出的操作有效。Done 关闭时撤销请求，只有收到肯定回复后才能读取 Selected。
type Approval struct {
	RunID             sdk.RunID
	CallID            sdk.CallID
	Tool              sdk.ToolRef
	Workspace, Detail string
	EditLines         []string
	Commands          []string
	CommandTools      []sdk.ToolRef
	Selected          []bool
	Reply             chan<- bool
	Done              <-chan struct{}

	top, height, last int
	displayed         int // 上次实际显示到的末行，窗口过小时不能跳过任何一页。
	width, rows       int
	choice            int
	offerGit, withGit bool
	shown             bool
	cursor            int
	commandRows       []int
	pending           []int // 只显示尚待确认的命令，保留它们在原始 Selected 中的位置。
}

func (p *Approval) selection(i int) *bool {
	if len(p.pending) > 0 {
		i = p.pending[i]
	}
	return &p.Selected[i]
}

func (a *app) pendingApproval() *Approval {
	for len(a.approvals) != 0 {
		request := &a.approvals[0]
		select {
		case <-request.Done:
			a.confirmBypass = false
			a.endApproval(request, false)
			a.approvals = a.approvals[1:]
		default:
			return request
		}
	}
	return nil
}

func (a *app) endApproval(p *Approval, allow bool) {
	v := a.approvalView(p)
	if v == nil {
		return
	}
	v.op.resumeClock()
	if allow && p.offerGit && p.withGit && v.permission != planOnly {
		v.op.gitOnce = map[sdk.ToolRef]string{"git_status": p.Workspace, "git_diff": p.Workspace}
	}
}

func (p *Approval) options() []string {
	if len(p.Commands) == 0 {
		switch {
		case p.editsFile():
			return []string{"是", "是，本会话自动接受文件修改", "否"}
		case p.Tool == "command" || p.Tool == "git_diff" || p.Tool == "git_status":
			return []string{"是", "是，本会话允许完全相同的命令", "否"}
		}
	}
	return []string{"是", "否"}
}

func (a *app) handleApproval(key keyEvent) bool {
	p := a.pendingApproval()
	if p == nil {
		return false
	}
	if key.pasted {
		return true
	}
	n := len(p.options())
	if key.kind == insert && len(key.text) == 1 && key.text[0] >= '1' && key.text[0] < '1'+byte(n) {
		if p.shown {
			p.choice = int(key.text[0] - '1')
		}
		key.kind = submit
	}
	// 未完整展示时，确认键只翻一页，不做决定，也不记住授权。
	if key.kind == submit && !p.shown {
		key.kind = pageDown
	}
	switch key.kind {
	case cycleMode:
		if a.canBypass(p) {
			a.confirmBypass, a.bypassShown = true, false
		}
	case completeCommand:
		if p.offerGit && p.shown {
			p.withGit = !p.withGit
		}
	case pageUp:
		p.top = max(0, p.top-p.height)
		for p.cursor > 0 && p.commandRows[p.cursor] >= p.top+p.height {
			p.cursor--
		}
	case pageDown:
		p.top = min(p.last, p.top+p.height)
		for p.cursor+1 < len(p.commandRows) && p.commandRows[p.cursor] < p.top {
			p.cursor++
		}
	case moveUp, moveDown:
		if len(p.commandRows) == 0 {
			if key.kind == moveDown {
				p.choice = (p.choice + 1) % n
			} else {
				p.choice = (p.choice + n - 1) % n
			}
			break
		}
		if key.kind == moveDown {
			p.cursor = min(p.cursor+1, len(p.commandRows)-1)
		} else {
			p.cursor = max(0, p.cursor-1)
		}
		row := p.commandRows[p.cursor]
		// 命令可能跨页，选择下一条时也不能跳过未显示的参数。
		if row < p.top {
			p.top = max(row, p.top-p.height)
		} else if row >= p.top+p.height {
			p.top = min(p.top+p.height, row-p.height+1)
		}
	case insert:
		if key.text == " " && len(p.commandRows) > 0 {
			row := p.commandRows[p.cursor]
			if row >= p.top && row < p.top+p.height {
				selected := p.selection(p.cursor)
				*selected = !*selected
			}
		}
	case cancelRun, submit:
		allow := key.kind == submit && p.shown && p.choice < n-1
		if a.replyApproval(p, allow) && allow && p.choice == 1 {
			a.rememberApproval(p)
		}
	}
	return true
}

// 按键仅能答复当时显示的那一项。请求已撤销时不改变会话权限。
func (a *app) replyApproval(p *Approval, allow bool) bool {
	a.approvals = a.approvals[1:]
	select {
	case <-p.Done:
	default:
		select {
		case p.Reply <- allow:
			a.endApproval(p, allow)
			return true
		case <-p.Done:
		}
	}
	a.endApproval(p, false)
	return false
}

func (a *app) renderApproval(rows, width int, write func(...segment)) bool {
	p := a.pendingApproval()
	if p == nil {
		return false
	}
	session := ""
	var contextLines [][]segment
	for i, v := range a.views {
		if v.op != nil && v.op.id == p.RunID {
			session = a.sessionLabel(i)
			// 派发事件可能先于审批到达。当前等待确认的命令只出现在审批清单。
			prior := *v.op
			for n := len(prior.preview); n > 0; n-- {
				item := prior.preview[n-1]
				if item.tool.CallID == "" || item.tool.Status != "" {
					break
				}
				prior.preview = prior.preview[:n-1]
			}
			context := *v
			context.op = &prior
			contextLines = context.transcript(width)
			break
		}
	}
	if p.width != width || p.rows != rows {
		// 折行变化后，原来的行号不再代表已读内容。
		p.width, p.rows, p.top, p.cursor, p.displayed = width, rows, 0, 0, 0
	}
	spacious := rows >= 16
	lines, count := p.approvalLines(width, spacious)
	header, question := "Bash 命令", "是否继续？"
	hint := "↑↓ 选择 · Enter 确认 · Esc 取消"
	switch p.Tool {
	case "edit", "patch":
		header, question = "编辑文件", "是否应用这些修改？"
	case "create":
		header, question = "创建文件", "是否创建此文件？"
	case "git_diff":
		header = "Git 差异"
	case "git_status":
		header = "Git 状态"
	}
	if len(p.Commands) > 0 {
		header = fmt.Sprintf("Bash · %d 条命令", len(p.Commands))
		question = fmt.Sprintf("执行勾选的 %d 条命令？", count)
		if allowed := len(p.Selected) - len(p.Commands); allowed > 0 {
			question = fmt.Sprintf("执行勾选的 %d 条和已授权的 %d 条命令？", count, allowed)
		}
		hint = "↑↓ 选择 · 空格 勾选 · Enter 确认 · Esc 全拒绝"
	}
	if session != "" {
		limit := max(1, min(24, width-4-uniseg.StringWidth(header)))
		session = plain(session)
		if uniseg.StringWidth(session) > limit {
			session = fitCells(session, limit-1) + "…"
		}
		session = " · " + session
	}

	// 全部选项必须可见，尤其不能将会话授权裁成单次授权。
	var options []segment
	for i, label := range p.options() {
		mark, color := "  ", normalTone
		if i == p.choice {
			mark, color = "❯ ", activeTone
		}
		prefix := fmt.Sprintf(" %s%d. ", mark, i+1)
		for _, part := range wrapCells(label, width-6) {
			options = append(options, segment{prefix + part, color})
			prefix = "      "
		}
	}

	const gitLabel = "Tab  本轮允许内置 git status 和 git diff 各一次（输出可发给模型）"
	v := a.approvalView(p)
	single := p.Tool == "edit" || p.Tool == "patch" || p.Tool == "command" && len(p.Commands) == 0
	p.offerGit = single && v != nil && v.op.gitOnce == nil && !strings.HasPrefix(v.op.input, "!") &&
		p.Workspace != "" && spacious && width >= uniseg.StringWidth(gitLabel)+5
	if !p.offerGit {
		p.withGit = false
	}
	// 短审批保留上方对话和进度，长审批逐页显示完整参数。
	room := rows - 3 - len(options)
	if p.offerGit {
		room--
	}
	footer, divider := room > 1, room > 2
	if footer {
		room--
	}
	if divider {
		room--
	}
	if spacious {
		room -= 3
	}
	p.height = min(room, len(lines))
	p.last = len(lines) - p.height
	p.top = min(p.top, p.last, p.displayed)
	p.displayed = p.top + p.height
	free := room - p.height
	contextLines = contextLines[max(0, len(contextLines)-free):]
	for _, line := range contextLines {
		write(line...)
	}
	for i := len(contextLines); i < free; i++ {
		write()
	}
	if divider {
		write(segment{strings.Repeat("─", width), borderTone})
	}
	write(segment{" " + header, brandTone}, segment{session, mutedTone})
	for _, line := range lines[p.top : p.top+p.height] {
		write(line)
	}
	if spacious {
		write(segment{strings.Repeat("╌", width), borderTone})
		write()
	}
	p.shown = p.top == p.last && (len(p.Commands) == 0 || count > 0 || len(p.Selected) > len(p.Commands))
	if p.last > 0 {
		hint = fmt.Sprintf("%d/%d · PgUp/PgDn 翻页 · %s", p.top+p.height, len(lines), hint)
	}
	if p.top < p.last {
		question = "PgDn 查看剩余内容 · Enter 翻页"
	} else if !p.shown {
		question = "未勾选命令"
	}
	if p.offerGit {
		check, color := " [ ] ", mutedTone
		if p.withGit {
			check, color = " [x] ", activeTone
		}
		write(segment{check + gitLabel, color})
	}
	write(segment{" " + question, normalTone})
	for _, option := range options {
		if !p.shown {
			option.color = mutedTone
		}
		write(option)
	}
	if spacious {
		write()
	}
	if footer {
		if a.canBypass(p) {
			hint += " · Shift+Tab 开启 Bypass"
		}
		write(segment{" " + hint, mutedTone})
	}
	return true
}

func (p *Approval) approvalLines(width int, spacious bool) ([]segment, int) {
	var lines []segment
	add := func(line string, color tone) {
		for _, text := range wrapCells(plain(line), width-1) {
			lines = append(lines, segment{" " + text, color})
		}
	}
	body := strings.TrimSuffix(p.Detail, "\n")
	switch {
	case len(p.Commands) > 0:
		add("工作区 "+p.Workspace, mutedTone)
		add(body, mutedTone)
	case p.Tool == "command" || p.Tool == "git_diff" || p.Tool == "git_status":
		// 进程审批的首行是命令，后续各行为工作目录和权限说明。
		var info string
		body, info, _ = strings.Cut(body, "\n")
		if purpose := commandPurpose(p.Tool, body); purpose != "" {
			add(purpose, normalTone)
		}
		for line := range strings.SplitSeq(info, "\n") {
			if line != "" {
				add(line, mutedTone)
			}
		}
	default:
		add("工作区 "+p.Workspace, mutedTone)
	}
	if spacious {
		lines = append(lines, segment{}, segment{strings.Repeat("╌", width), borderTone})
	}
	if len(p.Commands) == 0 {
		changes := strings.Split(body, "\n")
		if p.editsFile() && len(p.EditLines) > 0 {
			changes = append(changes[:1], p.EditLines...)
		}
		for _, line := range changes {
			color := normalTone
			if p.editsFile() && strings.HasPrefix(line, "+ ") {
				color = diffAddedTone
			} else if p.editsFile() && strings.HasPrefix(line, "- ") {
				color = diffRemovedTone
			}
			add(line, color)
		}
	}
	count := 0
	p.commandRows = p.commandRows[:0]
	for i, command := range p.Commands {
		p.commandRows = append(p.commandRows, len(lines))
		pointer, check, color := "  ", "[ ] ", mutedTone
		if *p.selection(i) {
			check, color = "[x] ", normalTone
			count++
		}
		if p.cursor == i {
			pointer, color = "❯ ", activeTone
		}
		for j, text := range wrapCells(plain(command), width-7) {
			prefix := "       "
			if j == 0 {
				prefix = " " + pointer + check
			}
			lines = append(lines, segment{prefix + text, color})
		}
	}
	return lines, count
}
