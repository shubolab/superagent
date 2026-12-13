package tui

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/rivo/uniseg"
)

const (
	beginFrame = "\x1b[?2026h\x1b[?25l\x1b[H"
	endFrame   = "\x1b[?2026l"
)

type tone string

const (
	normalTone  tone = ""
	brandTone   tone = "38;2;215;119;87"
	mutedTone   tone = "38;2;153;153;153"
	borderTone  tone = "38;2;136;136;136"
	activeTone  tone = "38;2;177;185;249"
	noticeTone  tone = "38;2;255;193;7"
	failureTone tone = "38;2;255;107;128"
	toolTone    tone = "38;5;115"
	codeTone    tone = "38;5;159;48;5;236"
)

// 系统终端使用索引色，避免 RGB 参数被显示成黑底黑字。
var indexedTone = map[tone]tone{
	brandTone: "38;5;173", mutedTone: "38;5;246", borderTone: "38;5;245",
	activeTone: "38;5;147", noticeTone: "38;5;214", failureTone: "38;5;203",
	userPromptTone: "38;5;246;48;5;237", userMessageTone: "38;5;231;48;5;237",
	assistantMarkTone: "39",
}

// 浅色主题沿用终端的背景与正文色，调整强调文字、代码和差异的对比度。
var lightTone = map[tone]tone{
	brandTone: "38;2;164;64;32", mutedTone: "38;2;84;90;100", borderTone: "38;2;145;150;157",
	activeTone: "38;2;51;70;170", noticeTone: "38;2;133;79;0", failureTone: "38;2;172;28;57",
	toolTone: "38;2;0;108;74", codeTone: "38;5;24;48;5;254", inlineCodeTone: "38;5;55",
	userPromptTone: "38;2;84;90;100;48;2;234;237;242", userMessageTone: "38;2;32;37;46;48;2;234;237;242",
	assistantMarkTone: "39", diffAddedTone: "38;5;22;48;5;194", diffRemovedTone: "38;5;88;48;5;224",
}

var lightIndexedTone = map[tone]tone{
	brandTone: "38;5;130", mutedTone: "38;5;240", borderTone: "38;5;246",
	activeTone: "38;5;25", noticeTone: "38;5;94", failureTone: "38;5;124",
	toolTone: "38;5;29", codeTone: lightTone[codeTone], inlineCodeTone: lightTone[inlineCodeTone],
	userPromptTone: "38;5;240;48;5;255", userMessageTone: "38;5;235;48;5;255",
	assistantMarkTone: "39", diffAddedTone: lightTone[diffAddedTone], diffRemovedTone: lightTone[diffRemovedTone],
}

type segment struct {
	text  string
	color tone
}

type helpPage struct {
	viewport
	settings bool
}

type viewport struct {
	top, total, height int
	pinned             bool
}

func (v *viewport) bottom() int { return max(0, v.total-v.height) }

func (v *viewport) move(kind keyKind) {
	if !v.pinned {
		v.top = v.bottom()
	}
	page := max(1, v.height-2)
	switch kind {
	case pageUp:
		v.top = max(0, v.top-page)
	case pageDown:
		v.top = min(v.bottom(), v.top+page)
	case followLatest:
		v.top = v.bottom()
	}
	v.pinned = v.top < v.bottom()
}

func (v *viewport) visible(total, height int) (int, int) {
	v.total, v.height = total, height
	if v.pinned {
		v.top = min(v.top, v.bottom())
	} else {
		v.top = v.bottom()
	}
	return v.top, min(total, v.top+height)
}

func (a *app) frame(rows, columns int) string {
	if rows <= 0 {
		rows = 24
	}
	if columns <= 0 {
		columns = 80
	}
	width := columns
	var palette map[tone]tone
	switch {
	case a.cfg.Theme == "light" && a.palette256:
		palette = lightIndexedTone
	case a.cfg.Theme == "light":
		palette = lightTone
	case a.palette256:
		palette = indexedTone
	}
	var out strings.Builder
	out.WriteString(beginFrame)
	line := 1
	write := func(parts ...segment) {
		if line > rows {
			return
		}
		out.WriteString("\x1b[2K")
		left := width
		for _, part := range parts {
			text := fitCells(part.text, left)
			left -= uniseg.StringWidth(text)
			if a.color && part.color != "" && text != "" {
				color := part.color
				if alt := palette[color]; alt != "" {
					color = alt
				}
				out.WriteString("\x1b[" + string(color) + "m" + text + "\x1b[0m")
			} else {
				out.WriteString(text)
			}
		}
		if line < rows {
			out.WriteString("\r\n")
		}
		line++
	}
	finish := func() string { out.WriteString(endFrame); return out.String() }
	if rows < 8 || width < 22 {
		a.bypassShown = false
		if p := a.pendingApproval(); p != nil {
			a.confirmBypass = false
			p.shown = false
		}
		write(segment{"SuperAgent", brandTone})
		if rows > 1 {
			write(segment{"请扩大终端窗口", mutedTone})
		}
		for line <= rows {
			write()
		}
		return finish()
	}
	pending := a.pendingApproval()
	if a.confirmBypass {
		a.drawBypass(rows, width, pending, write)
		return finish()
	}
	if pending != nil {
		write()
		a.renderApproval(rows, width, write)
		return finish()
	}
	v := a.views[a.selected]
	if a.help != nil && a.help.settings {
		a.drawSettings(rows, width, write)
		return finish()
	}
	if v.search != nil {
		v.search.render(rows, width, write, &out)
		return finish()
	}
	if a.picker != nil || v.reader != nil {
		write()
		if a.picker != nil {
			a.drawPicker(rows, width, 0, write, &out)
		} else {
			v.reader.render(rows, width, write)
		}
		return finish()
	}
	// 显式打开多个会话时才保留并行状态；普通对话只有一条滚动时间线。
	if a.showTabs() {
		a.tabs(width, write)
	}
	rule := segment{strings.Repeat("─", width), borderTone}
	v.inputWidth = width - 2
	input := v.draft.layout(v.inputWidth, min(maxComposerRows, max(1, rows-line-5)))
	room := rows - line + 1
	help := a.shortcuts(width, max(1, room-len(input.text)-4))
	meta := a.statusRows(v, width)
	commands := v.commands()
	mentions := v.mentions()
	if v.details || a.help != nil {
		commands, mentions = nil, nil
	}
	dock := len(input.text) + 3
	if len(help) > 0 {
		dock += len(help) - 1
	}
	if v.details {
		dock = 2 + len(help)
	}
	free := max(0, room-dock-1)
	menuHeight := min(5, max(len(commands), len(mentions)), free)
	if menuHeight > 0 {
		meta = nil
	}
	free -= menuHeight
	meta = meta[max(0, len(meta)-free):]
	free -= len(meta)
	queueHeight := min(2, len(v.queue), free)
	height := free - queueHeight + 1
	transcript := v.transcript(width)
	var banner [][]segment
	if v.firstVersion <= 1 {
		banner = a.banner(width)
	}
	total := len(banner) + len(transcript)
	first, end := v.scroll.visible(total, height)
	for i := first; i < end; i++ {
		if i < len(banner) {
			write(banner[i]...)
		} else {
			write(transcript[i-len(banner)]...)
		}
	}
	for n := end - first; n < height; n++ {
		write()
	}
	for i := len(v.queue) - queueHeight; i < len(v.queue); i++ {
		label := "待发送"
		if v.op == nil && !v.creating {
			label = "已暂停"
		}
		write(segment{fmt.Sprintf("  %s %d/%d · %s", label, i+1, len(v.queue), plain(v.queue[i])), mutedTone})
	}
	for _, r := range meta {
		write(r...)
	}
	if len(mentions) > 0 && menuHeight > 0 {
		start := max(0, v.mention.index-menuHeight+1)
		for i := start; i < start+menuHeight; i++ {
			mark, color := "    ", mutedTone
			if i == v.mention.index {
				mark, color = "  ❯ ", activeTone
			}
			write(segment{mark + plain(mentions[i]), color})
		}
	} else if menuHeight > 0 {
		v.commandIndex = min(v.commandIndex, len(commands)-1)
		start := max(0, v.commandIndex-menuHeight+1)
		for i := start; i < start+menuHeight; i++ {
			mark, color := "    ", mutedTone
			if i == v.commandIndex {
				mark, color = "  ❯ ", activeTone
			}
			write(segment{mark + padCells(commands[i].name, min(28, width/3)) + commands[i].label, color})
		}
	}
	write(rule)
	if v.details {
		if len(help) == 0 {
			if v.permission == bypass {
				write(segment{"  Bypass · 免审批", failureTone}, segment{" · 完整记录 · Ctrl+O 返回", mutedTone})
			} else {
				write(segment{"  完整记录 · Ctrl+O 返回 · ? 快捷键", mutedTone})
			}
		} else {
			for _, s := range help {
				write(s...)
			}
			write(segment{"  Esc 返回", mutedTone})
		}
		return finish()
	}
	caretRow := line + input.row
	for i, text := range input.text {
		mark := "  "
		if i == 0 {
			mark = "❯ "
		}
		if i == 0 && a.coding() && strings.HasPrefix(text, "!") {
			write(segment{"! ", brandTone}, segment{text[1:], normalTone})
		} else {
			write(segment{mark + text, normalTone})
		}
	}
	write(rule)
	switch {
	case len(help) > 0:
		for _, s := range help {
			write(s...)
		}
	case a.exitHint() != "":
		write(segment{"  " + a.exitHint(), noticeTone})
	default:
		write(a.footer(v, width)...)
	}
	if v.editable() {
		caretColumn := 3 + input.column
		if a.coding() && input.row == 0 && strings.HasPrefix(input.text[0], "!") && input.column > 0 {
			caretColumn--
		}
		fmt.Fprintf(&out, "\x1b[%d;%dH\x1b[?25h", caretRow, caretColumn)
	}
	return finish()
}

func (a *app) banner(width int) [][]segment {
	model := plain(a.cfg.ModelID)
	if model == "" {
		model = plain(string(a.cfg.Request.Model))
	}
	space := "未连接工作区"
	if a.cfg.Workspace != "" {
		space = plain(a.cfg.Workspace)
		if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(space, home+"/") {
			space = "~" + space[len(home):]
		}
		if a.coding() {
			model += " · 编程模式"
		} else {
			model += " · 只读"
		}
	}
	// 自有像素终端图标，文字列从第 12 格开始。
	return [][]segment{
		nil,
		{{" ▟▀▀▀▀▀▙   ", brandTone}, {"SuperAgent", messageBoldTone}, {"  dev", mutedTone}},
		{{" ▌ ▸ ▂ ▐   ", brandTone}, {model, mutedTone}},
		{{" ▝▀▘ ▝▀▘   ", brandTone}, {space, mutedTone}},
		nil,
	}
}

func (a *app) statusRows(v *view, width int) [][]segment {
	if v.details {
		return nil
	}
	var lines [][]segment
	if v.loadingOlder {
		lines = append(lines, []segment{{"  读取更早对话…", mutedTone}})
	} else if v.olderFailed {
		lines = append(lines, []segment{{"  历史读取失败，PgUp 重试", failureTone}})
	} else if v.firstVersion > 1 && !v.scroll.pinned {
		lines = append(lines, []segment{{"  PgUp 查看更早对话", mutedTone}})
	}
	if v.notice != "" {
		lines = append(lines, []segment{{"  " + plain(v.notice), noticeTone}})
	}
	if v.interruptible() && !v.scroll.pinned {
		const dots = "·✢✳✶✻✽✻✶✳✢"
		frame := time.Now().UnixMilli() / 140 % int64(len([]rune(dots)))
		label := "正在创建会话…"
		if v.op != nil {
			label = v.op.activity(v.status, width-2, time.Now())
		}
		lines = append(lines, []segment{{string([]rune(dots)[frame]) + " " + label, brandTone}})
	} else if v.op == nil && v.ready && len(v.history) == 0 && width >= 42 {
		label := "● " + plain(a.cfg.ModelID)
		if a.cfg.ContextTokens > 0 {
			label = fmt.Sprintf("● %gk 上下文预算", float64(a.cfg.ContextTokens)/1000)
		}
		if len(label) > len("● ") {
			lines = append(lines, []segment{{strings.Repeat(" ", max(0, width-uniseg.StringWidth(label)-2)) + label, mutedTone}})
		}
	}
	return lines
}

func (m permissionMode) label() (string, tone) {
	switch m {
	case bypass:
		return "⏵⏵ Bypass · 免审批", failureTone
	case acceptEdits:
		return "⏵⏵ 自动接受编辑", noticeTone
	case planOnly:
		return "⏸ 计划模式 · 只读", activeTone
	default:
		return "⏸ 手动审批", mutedTone
	}
}

func (a *app) footer(v *view, width int) []segment {
	var hints []string
	switch {
	case v.scroll.pinned:
		hints = append(hints, fmt.Sprintf("历史 %d/%d · Ctrl+End 最新", v.scroll.top+1, v.scroll.total))
	case v.status == "待保存":
		hints = append(hints, "Enter 重试保存")
	case v.status == "可继续" || v.status == "原进程占用":
		hints = append(hints, "Enter 继续原 Run")
	case v.op != nil && v.op.interrupted:
		hints = append(hints, "Ctrl+L 重连")
	case len(v.queue) > 0:
		hints = append(hints, "↑ 取回编辑")
		if v.op == nil && !v.creating {
			hints = append(hints, "Enter 继续队列")
		}
	case a.coding() && strings.HasPrefix(v.draft.text(), "!"):
		if v.permission == bypass {
			hints = append(hints, "Enter 直接执行 · Esc 返回对话")
		} else {
			hints = append(hints, "本机命令 · Enter 提交审批 · Esc 返回对话")
		}
	case v.interruptible():
		hints = append(hints, "Esc 取消 · Ctrl+Enter 补充本轮")
	case len(v.stash.draft) > 0:
		hints = append(hints, "Ctrl+S 恢复草稿")
	case v.ready && len(v.draft.draft) == 0:
		hints = append(hints, "? 快捷键")
	}
	mode, color := "", mutedTone
	if a.coding() {
		mode, color = v.permission.label()
	}
	if a.coding() && !v.interruptible() && len(v.queue) == 0 && width >= 50 {
		if v.permission == bypass {
			mode += " (Shift+Tab 退出)"
		} else {
			mode += " (shift+tab 切换)"
		}
	}
	if len(v.allowedCommands) > 0 {
		mode += fmt.Sprintf(" · %d 条已允许", len(v.allowedCommands))
	}
	text := strings.Join(hints, " · ")
	sep := ""
	if mode != "" && text != "" {
		sep = " · "
	}
	if uniseg.StringWidth(mode+sep+text) > width-2 && text != "" {
		if v.permission == bypass {
			mode = "Bypass"
		} else {
			mode, sep = "", ""
		}
	}
	parts := []segment{{"  " + mode, color}, {sep + text, mutedTone}}
	if !a.showTabs() && (v.title != "" || v.status != "" && v.status != "空闲") {
		title := a.sessionLabel(a.selected)
		if v.status != "" && v.status != "空闲" {
			title += " · " + v.status
		}
		gap := width - 4 - uniseg.StringWidth(mode+sep+text+title)
		if gap <= 0 && v.status != "" && v.status != "空闲" {
			title = plain(v.status)
			gap = width - 4 - uniseg.StringWidth(mode+sep+text+title)
		}
		if gap > 0 {
			parts = append(parts, segment{strings.Repeat(" ", gap) + title, statusTone(v.status)})
		}
	}
	return parts
}

func (a *app) drawSettings(rows, width int, write func(...segment)) {
	var lines []segment
	add := func(text string, color tone) {
		for _, line := range wrapCells(plain(text), width-4) {
			lines = append(lines, segment{"  " + line, color})
		}
	}
	if a.coding() {
		mode, color := a.views[a.selected].permission.label()
		add("当前会话 · "+mode, color)
	}
	if a.cfg.ConfigPath != "" {
		add("配置文件 · "+a.cfg.ConfigPath, mutedTone)
	}
	add("", normalTone)
	for line := range strings.Lines(a.cfg.Settings) {
		add(strings.TrimSuffix(line, "\n"), normalTone)
	}
	note := "  修改配置文件后重启生效"
	if width < 34 {
		note = "  重启生效"
	}
	write(segment{"  当前配置", brandTone}, segment{note, mutedTone})
	start, end := a.help.visible(len(lines), rows-2)
	for _, line := range lines[start:end] {
		write(line)
	}
	for i := end - start; i < rows-2; i++ {
		write()
	}
	hint := "  Esc 返回"
	if end-start < len(lines) {
		hint += "  PgUp/PgDn"
		if width >= 38 {
			hint += fmt.Sprintf(" 翻页 · %d/%d", end, len(lines))
		}
	}
	write(segment{hint, mutedTone})
}

func (a *app) shortcuts(width, limit int) [][]segment {
	if a.help == nil {
		return nil
	}
	columns := [][]string{
		{"!  本机命令", "/ 命令 · /config 配置", "@  工作区文件", "/resume  恢复会话", "Tab  补全命令", "↑ ↓  历史输入", "Esc  返回"},
		{"Esc  中断当前回复", "Shift+Tab  切换权限", "Ctrl+O  完整记录", "Ctrl+R  搜索输入", "Ctrl+Enter  补充本轮", "Ctrl+J  换行", "Ctrl+L  重绘或重连"},
		{"Ctrl+U  删除至行首", "Ctrl+W  删除上一词", "Ctrl+Y  粘贴删除内容", "Ctrl+S  暂存或恢复", "Ctrl+G  外部编辑器", "Ctrl+C  清空或中断", "Ctrl+D  连按两次退出"},
	}
	if a.coding() {
		columns[0][4] = "/bypass  免审批"
	} else {
		columns[0][0], columns[0][2] = "/clear  新对话", "PgUp  更早对话"
		columns[1][1] = "Ctrl+End  回到最新"
	}
	n := min(len(columns), max(1, width/25))
	// 常规的 80 列终端把更多编辑操作放在下方，避免文字贴在相邻列。
	if n == 3 && width < 92 {
		columns[0] = append(columns[0], "/clear  新对话", "PgUp  更早记录")
		if !a.coding() {
			columns[0][7], columns[0][8] = "/tools  工具详情", "F1  帮助"
		}
		columns[1] = append(columns[1], "Esc 两次  清空草稿", "Ctrl+X Ctrl+S  补充本轮")
		columns[2] = append(columns[2], "Ctrl+A/E  行首或行尾", "Ctrl+K  删除至行尾")
	}
	var lines [][]segment
	for i := 0; i < len(columns); i += n {
		for j := range columns[0] {
			var row []segment
			for k, col := range columns[i:min(len(columns), i+n)] {
				w := width / n
				if n == 3 && width < 92 {
					w = [3]int{22, 31, width - 53}[k]
				} else if n == 3 {
					w = [3]int{24, 35, width - 59}[k]
				}
				row = append(row, segment{padCells("  "+col[j], w), mutedTone})
			}
			lines = append(lines, row)
		}
	}
	start, end := a.help.visible(len(lines), limit)
	if end-start < len(lines) {
		lines[end-1] = []segment{{"  PgUp/PgDn 翻页 · Esc 返回", mutedTone}}
	}
	return lines[start:end]
}

func (a *app) sessionLabel(index int) string {
	if name := a.views[index].title; name != "" {
		return plain(name)
	}
	return "新对话"
}

// 新开或恢复其他会话后统一使用选择器，避免切换时只在启动列表内循环。
func (a *app) showTabs() bool {
	return len(a.cfg.Sessions) > 1 && len(a.views) == len(a.cfg.Sessions)
}

func (a *app) tabs(width int, write func(...segment)) {
	var tabs []segment
	used := 0
	for i := range a.cfg.Sessions {
		v := a.views[i]
		label := fitCells(a.sessionLabel(i), max(6, width/len(a.cfg.Sessions)-14))
		if v.status != "空闲" && v.status != "" {
			label += " · " + v.status
		}
		color := statusTone(v.status)
		if i == a.selected {
			label, color = "["+label+"]", activeTone
		}
		if i > 0 {
			tabs = append(tabs, segment{"    ", normalTone})
			used += 4
		}
		tabs = append(tabs, segment{label, color})
		used += uniseg.StringWidth(label)
	}
	if used > width {
		write(tabs[a.selected*2])
		if len(a.cfg.Sessions) > 2 {
			write(segment{fmt.Sprintf("%d/%d · Alt+Tab 切换", a.selected+1, len(a.cfg.Sessions)), mutedTone})
			return
		}
		for i := range a.cfg.Sessions {
			if i != a.selected {
				write(tabs[i*2])
				break
			}
		}
		return
	}
	write(tabs...)
}

func statusTone(status string) tone {
	switch status {
	case "运行失败", "启动失败", "创建失败", "历史不可用", "取消请求失败":
		return failureTone
	case "排队中", "可继续", "恢复排队中", "待保存", "待核对", "原进程占用":
		return noticeTone
	case "运行中", "恢复中", "取消中", "保存中", "已完成":
		return toolTone
	default:
		return mutedTone
	}
}

func padCells(value string, width int) string {
	value = fitCells(value, width)
	return value + strings.Repeat(" ", max(0, width-uniseg.StringWidth(value)))
}

func fitCells(text string, width int) string {
	if width <= 0 {
		return ""
	}
	used, end := 0, 0
	chars := uniseg.NewGraphemes(text)
	for chars.Next() {
		used += chars.Width()
		if used > width {
			break
		}
		_, end = chars.Positions()
	}
	return text[:end]
}

func wrapCells(text string, width int) []string {
	if text == "" {
		return []string{""}
	}
	var lines []string
	for text != "" {
		chars := uniseg.NewGraphemes(text)
		widthUsed, end, breakAt := 0, 0, 0
		for chars.Next() {
			if widthUsed+chars.Width() > width && end != 0 {
				break
			}
			widthUsed += chars.Width()
			_, end = chars.Positions()
			if chars.LineBreak() == uniseg.LineCanBreak {
				breakAt = end
			}
		}
		if end < len(text) && breakAt > 0 {
			end = breakAt
		}
		lines = append(lines, strings.TrimRight(text[:end], " "))
		text = text[end:]
	}
	return lines
}

func (v *view) transcript(width int) [][]segment {
	if v.wrappedWidth != width {
		v.wrapped = appendRows(nil, v.history, width, v.details)
		v.wrappedWidth = width
	}
	rows := v.wrapped
	if v.op != nil {
		rows = appendRows(rows, v.op.blocks(), width, v.details)
	}
	return rows
}

func appendRows(rows [][]segment, blocks []block, width int, details bool) [][]segment {
	for i := 0; i < len(blocks); i++ {
		b := blocks[i]
		if len(rows) > 0 {
			rows = append(rows, nil)
		}
		switch b.kind {
		case userBlock:
			prompt := "❯ "
			for line := range strings.SplitSeq(strings.TrimSuffix(b.text, "\n"), "\n") {
				for _, part := range wrapCells(plain(line), width-2) {
					rows = append(rows, []segment{{prompt, userPromptTone}, {padCells(part, width-2), userMessageTone}})
					prompt = "  "
				}
			}
		case assistantBlock:
			rows = assistantRows(rows, b.text, width)
		case toolBlock:
			if !details {
				if n, summary, targets := exploration(blocks[i:], width); n > 0 {
					rows = messageLine(rows, width, segment{"⏺ ", toolTone}, segment{summary, mutedTone})
					rows = messageLine(rows, width, segment{"  ⎿  ", mutedTone}, segment{targets, normalTone})
					i += n - 1
					continue
				}
			}
			if !details && b.tool == "read" && b.status == "" && b.text != "" {
				paths := []string{b.text}
				for i+1 < len(blocks) {
					next := blocks[i+1]
					if next.tool != b.tool || next.status != "" || next.text == "" {
						break
					}
					paths = append(paths, next.text)
					i++
				}
				if len(paths) > 1 {
					b.text = strings.Join(paths, ", ")
					b.preview = fmt.Sprintf("读取 %d 次", len(paths))
				}
			}
			rows = toolRows(rows, b, width, details)
		default:
			color := mutedTone
			if b.kind == noticeBlock {
				color = noticeTone
			} else if b.kind == errorBlock {
				color = failureTone
			}
			rows = messageLine(rows, width, segment{"∷ ", color}, segment{plain(b.text), color})
		}
	}
	return rows
}

const (
	userPromptTone    tone = "38;2;153;153;153;48;2;55;55;55"
	userMessageTone   tone = "38;2;255;255;255;48;2;55;55;55"
	assistantMarkTone tone = "38;2;255;255;255"
	messageBoldTone   tone = "1"
	inlineCodeTone    tone = "38;5;147"
	diffAddedTone     tone = "38;5;157;48;5;22"
	diffRemovedTone   tone = "38;5;224;48;5;52"
)

func toolRows(rows [][]segment, b block, width int, details bool) [][]segment {
	target := "(" + b.text + ")"
	if b.text == "" && codingLabels[b.tool] != "" {
		target = ""
	}
	rows = messageLine(rows, width, segment{"⏺ ", b.mark}, segment{toolName(b.tool), messageBoldTone}, segment{target, normalTone})
	lead := segment{"  ⎿  ", mutedTone}
	if b.status != "" {
		rows = messageLine(rows, width, lead, segment{b.status, b.mark})
		lead.text = "     "
	}
	sections := b.detail
	if !details || len(sections) == 0 {
		if b.preview == "" {
			return rows
		}
		sections = append([]segment{{b.preview, normalTone}}, b.changes...)
		if b.folded != "" {
			sections = append(sections, foldNote(b.folded, len(b.detail) == 0))
		}
	}
	diff := b.tool == "git_diff" || b.tool == "command" && (strings.HasPrefix(b.preview, "diff --git ") || strings.Contains(b.preview, "\ndiff --git "))
	for _, section := range sections {
		for line := range strings.SplitSeq(strings.TrimSuffix(section.text, "\n"), "\n") {
			color := section.color
			if diff && color == normalTone {
				switch {
				case strings.HasPrefix(line, "diff --git "), strings.HasPrefix(line, "@@"), strings.HasPrefix(line, "+++ "), strings.HasPrefix(line, "--- "):
					color = mutedTone
				case strings.HasPrefix(line, "+"):
					color = diffAddedTone
				case strings.HasPrefix(line, "-"):
					color = diffRemovedTone
				}
			}
			rows = messageLine(rows, width, lead, segment{plain(line), color})
			lead.text = "     "
		}
	}
	return rows
}

// 首行标记和后续行的缩进按终端列宽对齐。样式分段不改变文本的换行宽度。
func messageLine(rows [][]segment, width int, lead segment, parts ...segment) [][]segment {
	indent := uniseg.StringWidth(lead.text)
	room := max(2, width-indent)
	row := []segment{lead}
	left := room
	for _, p := range parts {
		for p.text != "" {
			piece := fitCells(p.text, left)
			if len(piece) < len(p.text) {
				if space := strings.LastIndexByte(piece, ' '); space > 0 && strings.TrimSpace(piece[:space]) != "" {
					piece = piece[:space+1]
				}
			}
			if piece != "" {
				row = append(row, segment{piece, p.color})
				left -= uniseg.StringWidth(piece)
				p.text = p.text[len(piece):]
			}
			if p.text != "" {
				rows = append(rows, row)
				row = []segment{{strings.Repeat(" ", indent), normalTone}}
				left = room
			}
		}
	}
	return append(rows, row)
}

func assistantRows(rows [][]segment, text string, width int) [][]segment {
	lead := segment{"⏺ ", assistantMarkTone}
	inCode := false
	for line := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		line = plain(strings.ReplaceAll(line, "\t", "    "))
		fence := strings.TrimSpace(line)
		if fence == "```" || !inCode && strings.HasPrefix(fence, "```") && !strings.Contains(fence[3:], "```") {
			inCode = !inCode
			continue
		}
		if inCode {
			rows = messageLine(rows, width, lead, segment{line, codeTone})
		} else {
			rows = messageLine(rows, width, lead, markdownLine(line)...)
		}
		lead.text = "  "
	}
	return rows
}

func markdownLine(line string) []segment {
	color := normalTone
	heading := strings.TrimLeft(line, "#")
	if n := len(line) - len(heading); n > 0 && n <= 6 && strings.HasPrefix(heading, " ") {
		line, color = heading[1:], messageBoldTone
	}
	if strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") {
		line = "• " + line[2:]
	}
	var parts []segment
	for line != "" {
		i := strings.IndexAny(line, "*`")
		if i < 0 {
			parts = append(parts, segment{line, color})
			break
		}
		mark, style := "`", inlineCodeTone
		if line[i] == '*' {
			mark, style = "**", messageBoldTone
		}
		if !strings.HasPrefix(line[i:], mark) {
			parts = append(parts, segment{line[:i+1], color})
			line = line[i+1:]
			continue
		}
		body, rest, closed := strings.Cut(line[i+len(mark):], mark)
		if !closed {
			parts = append(parts, segment{line, color})
			break
		}
		if i > 0 {
			parts = append(parts, segment{line[:i], color})
		}
		parts = append(parts, segment{body, style})
		line = rest
	}
	return parts
}

// 连续的成功浏览操作折叠为一组。失败、未完成的工具和模型文字都打断分组。
func exploration(blocks []block, width int) (int, string, string) {
	var listed, searched, read int
	var targets []string
loop:
	for _, b := range blocks {
		if b.kind != toolBlock || b.status != "" || b.text == "" {
			break
		}
		switch b.tool {
		case "list":
			listed++
		case "glob", "grep":
			searched++
		case "read":
			read++
		default:
			break loop
		}
		targets = append(targets, b.text)
	}
	n := len(targets)
	if n < 3 || read == n {
		return 0, "", ""
	}
	var summary []string
	if listed != 0 {
		summary = append(summary, fmt.Sprintf("列目录 %d 次", listed))
	}
	if searched != 0 {
		summary = append(summary, fmt.Sprintf("搜索 %d 次", searched))
	}
	if read != 0 {
		summary = append(summary, fmt.Sprintf("读取 %d 次", read))
	}
	text := strings.Join(targets, " · ")
	if uniseg.StringWidth(text) > width-5 {
		text = fitCells(text, width-6) + "…"
	}
	return n, strings.Join(summary, " · ") + " · Ctrl+O 展开", text
}
