// Package tui presents local SDK conversations in a terminal.
package tui

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	sdk "github.com/shubolab/superagent"
	files "github.com/shubolab/superagent/internal/session"
)

type Config struct {
	PermissionMode string // 新编程会话的默认权限，不包含 Bypass。
	Theme          string // auto、light、dark 或 none。
	Bypass         bool   // 只为启动时选中的会话跳过交互审批。
	MentionRoot    *os.Root
	ContextTokens  uint64
	Approvals      <-chan Approval
	Client         *sdk.Client
	Sessions       []sdk.SessionID // Explicit sessions to open at startup.
	ListSessions   func(context.Context) ([]files.Summary, error)
	Store          sdk.SessionConfig
	Request        sdk.StartRequest
	ModelID        string
	Workspace      string
	ConfigPath     string
	Settings       string // 脱敏后的生效配置，仅供本地查看。
}

type services struct {
	open    func(*sdk.Client, context.Context, sdk.SessionID, sdk.SessionConfig) (*sdk.Session, error)
	start   func(*sdk.Session, context.Context, sdk.StartRequest) <-chan sdk.StartUpdate
	resume  func(*sdk.Session, context.Context, sdk.RunID) <-chan sdk.StartUpdate
	observe func(*sdk.Run, context.Context) (sdk.EventStream, error)
	wait    func(*sdk.Run, context.Context) (sdk.Result, error)
	cancel  func(*sdk.Run, context.Context) error
	commit  func(*sdk.Session, context.Context, sdk.RunID) (sdk.SessionCommit, error)
}

type app struct {
	confirmBypass bool
	bypassShown   bool
	approvals     []Approval
	help          *helpPage
	cfg           Config
	services      services
	ctx           context.Context
	inbox         chan notification
	views         []*view
	selected      int
	exiting       bool
	color         bool
	palette256    bool
	picker        *sessionPicker

	exitRequested bool
	exitKey       keyKind
	exitAt        time.Time
}

type view struct {
	mention         *mentionMenu
	reader          *outputReader
	id              sdk.SessionID
	title           string
	updated         time.Time
	session         *sdk.Session
	draft           composer
	stash           composer
	permission      permissionMode
	allowedCommands map[string]bool
	search          *historySearch
	beforeRecall    composer
	recallIndex     int
	cleared         string
	inputWidth      int
	commandIndex    int
	commandsHidden  bool
	escapeAt        time.Time
	prefixAt        time.Time
	scroll          viewport
	history         []block
	wrapped         [][]segment
	wrappedWidth    int
	details         bool
	firstVersion    uint64
	loadingOlder    bool
	olderFailed     bool
	queue           []string
	steering        sdk.RunID
	notice          string
	status          string
	ready           bool
	creating        bool
	sendOnLoad      string
	unsent          bool
	op              *operation
}

type operation struct {
	started, pausedAt, toolAt time.Time
	paused                    time.Duration
	lastEvent                 sdk.EventKind
	gitOnce                   map[sdk.ToolRef]string
	editPreviews              map[sdk.CallID][]segment
	id                        sdk.RunID
	input                     string
	startCancel               context.CancelFunc
	observeCancel             context.CancelFunc
	run                       *sdk.Run
	cancelRequested           bool
	cancelSent                bool
	unknown                   bool
	waiting                   bool
	saving                    bool
	saveReady                 bool
	recovered                 bool
	terminal                  *sdk.Result
	final                     []block
	seq                       uint64
	preview                   []activityEntry
	previewBytes              int
	truncated                 bool
	interrupted               bool
	reconnecting              bool
	missing                   uint64
}

type target struct {
	index int
	id    sdk.RunID
}

type notification struct {
	target
	value any
}

type observationResumed struct{}
type observationEnded struct{}
type waitReply struct {
	result sdk.Result
	err    error
}
type saveReply struct {
	receipt sdk.SessionCommit
	turn    *sdk.SessionTurn
	err     error
}
type cancelReply struct{ err error }
type steerReply struct{ err error }

func open(ctx context.Context, cfg Config) (*app, error) {
	if cfg.Client == nil || cfg.Request.Model == "" {
		return nil, sdk.ErrInvalidConfiguration
	}
	a := &app{
		cfg: cfg, ctx: ctx, inbox: make(chan notification, 64),
		services: services{
			open: (*sdk.Client).OpenSession, start: (*sdk.Session).StartWithProgress,
			resume:  (*sdk.Session).ResumeAdmittedWithProgress,
			observe: (*sdk.Run).Observe, wait: (*sdk.Run).Wait, cancel: (*sdk.Run).Cancel,
			commit: (*sdk.Session).CommitPendingResult,
		},
	}
	for _, id := range cfg.Sessions {
		if id == "" || a.viewIndex(id) >= 0 {
			return nil, sdk.ErrInvalidConfiguration
		}
		a.views = append(a.views, &view{id: id, title: string(id), status: "读取中", permission: a.initialPermission()})
	}
	if len(a.views) == 0 {
		a.newSession()
	}
	if cfg.Bypass {
		if !a.coding() || cfg.Workspace == "" {
			return nil, sdk.ErrInvalidConfiguration
		}
		a.views[a.selected].permission = bypass
	}
	return a, nil
}

func (a *app) key(key keyEvent) {
	if key.kind != a.exitKey || a.help != nil || a.picker != nil || len(a.approvals) > 0 {
		a.exitAt = time.Time{}
	}
	if key.kind == interrupt && (a.help != nil || a.picker != nil || a.pendingApproval() != nil) {
		key.kind = cancelRun
	}
	if a.confirmBypass {
		a.bypassKey(key)
		return
	}
	if a.handleApproval(key) {
		return
	}
	if a.help != nil {
		switch key.kind {
		case cancelRun, submit, showHelp:
			a.help = nil
			return
		case pageUp, pageDown, followLatest:
			a.help.move(key.kind)
			return
		default:
			a.help = nil
			if key.kind == insert && key.text == "?" && !key.pasted {
				return
			}
		}
	}
	if a.picker != nil {
		a.pickerKey(key)
		return
	}
	v := a.views[a.selected]
	defer a.refreshMention(v)
	if v.reader != nil && key.kind != newSession && key.kind != switchSession && key.kind != listSessions {
		if key.kind == interrupt {
			key.kind = cancelRun
		}
		a.outputKey(v, key.kind)
		return
	}
	if v.details {
		switch key.kind {
		case cancelRun:
			v.details, v.wrappedWidth = false, 0
			return
		case insert, reverseSearch:
			if key.text != "?" || key.pasted {
				v.details, v.wrappedWidth = false, 0
			}
		case submit:
			return
		}
	}
	if v.search != nil {
		a.searchKey(v, key)
		return
	}
	if key.kind != cancelRun {
		v.escapeAt = time.Time{}
	}
	if key.kind == toggleStash && time.Since(v.prefixAt) < 2*time.Second {
		key.kind = steer
	}
	v.prefixAt = time.Time{}
	if key.kind == interrupt || key.kind == quit {
		if key.kind == interrupt && v.interruptible() {
			a.cancelCurrent(v)
			return
		}
		if len(v.draft.draft) == 0 {
			a.confirmExit(key.kind)
			return
		}
		a.exitAt = time.Time{}
		if key.kind == interrupt {
			if v.editable() {
				v.clearDraft()
			}
			return
		}
		key.kind = deleteForward
	}
	if a.mentionKey(v, key) {
		return
	}
	if v.commandKey(&key) {
		return
	}
	switch key.kind {
	case prefixKey:
		v.prefixAt = time.Now()
	case cycleMode:
		a.cycleMode()
	case toggleBypass:
		if v.permission == bypass {
			a.cycleMode()
		} else if !a.coding() || a.cfg.Workspace == "" {
			v.notice = "Bypass 需要使用 -coding -workspace <项目目录> 启动"
		} else {
			a.confirmBypass, a.bypassShown = true, false
		}
	case reverseSearch:
		if v.editable() {
			v.search = &historySearch{}
			a.filterHistory(v)
		}
	case toggleStash:
		if v.editable() {
			v.draft, v.stash = v.stash, v.draft
			v.resetRecall()
		}
	case showHelp, showConfig:
		a.help = &helpPage{viewport: viewport{pinned: true}, settings: key.kind == showConfig}
	case showOutput:
		a.outputKey(v, key.kind)
	case switchSession:
		if a.showTabs() {
			a.selected = (a.selected + 1) % len(a.cfg.Sessions)
		} else {
			a.openPicker()
		}
	case newSession:
		a.newSession()
	case listSessions:
		a.openPicker()
	case submit:
		if v.steering != "" {
			return
		}
		if pos := v.draft.cursor; v.editable() && pos > 0 && v.draft.draft[pos-1] == '\\' {
			v.draft.edit(keyEvent{kind: backspace})
			v.editDraft(keyEvent{kind: insert, text: "\n"})
			return
		}
		a.submit(a.selected)
	case steer:
		if a.coding() && (strings.HasPrefix(v.draft.text(), "!") || v.op != nil && strings.HasPrefix(v.op.input, "!")) {
			a.submit(a.selected)
		} else {
			a.steer(v)
		}
	case reconnect:
		if op := v.op; op != nil && op.interrupted && op.terminal == nil && op.run != nil {
			op.interrupted, op.reconnecting = false, true
			a.observeRun(target{a.selected, op.id}, op)
		}
	case cancelRun:
		if a.coding() && strings.HasPrefix(v.draft.text(), "!") {
			v.draft.replace(strings.TrimPrefix(v.draft.text(), "!"))
			v.resetRecall()
			return
		}
		if v.interruptible() {
			a.cancelCurrent(v)
		} else if v.editable() && len(v.draft.draft) > 0 {
			if time.Since(v.escapeAt) < doubleKeyDelay {
				v.clearDraft()
			} else {
				v.escapeAt = time.Now()
			}
		}
	case toggleTools:
		v.details = !v.details
		v.wrappedWidth = 0
	case pageUp, pageDown, followLatest:
		top := v.scroll.top
		v.scroll.move(key.kind)
		if key.kind == pageUp && v.scroll.top == 0 && v.firstVersion > 1 && !v.loadingOlder {
			v.loadingOlder, v.olderFailed, v.scroll.pinned = true, false, true
			go a.loadOlder(a.selected, v.session, v.firstVersion-1, max(0, v.scroll.height-2-top))
		}
	default:
		if v.editable() {
			if key.kind == insert && key.text == "?" && !key.pasted && len(v.draft.draft) == 0 {
				a.help = &helpPage{viewport: viewport{pinned: true}}
				return
			}
			v.editDraft(key)
		}
	}
}

func (v *view) interruptible() bool {
	return v.sendOnLoad != "" || v.op != nil && v.op.terminal == nil && (v.op.startCancel != nil || v.op.run != nil)
}

func (a *app) cancelCurrent(v *view) {
	if v.sendOnLoad != "" {
		v.restoreInput(v.sendOnLoad)
		v.sendOnLoad = ""
	}
	a.stop(v)
}

func (v *view) editable() bool {
	if v.steering != "" {
		return false
	}
	if !v.ready {
		return v.creating
	}
	op := v.op
	return op == nil || op.startCancel != nil || op.waiting || op.saving
}

func (v *view) restoreInput(input string) {
	if len(v.draft.draft) == 0 && len(v.queue) == 0 {
		v.draft.replace(input)
	} else {
		v.queue = append([]string{input}, v.queue...)
	}
}

func (a *app) steer(v *view) {
	op := v.op
	if op == nil || op.run == nil || !op.waiting || op.cancelRequested || op.unknown || v.steering != "" {
		return
	}
	text := v.draft.text()
	if strings.TrimSpace(text) == "" {
		return
	}
	v.steering, v.notice = op.id, "正在补充本轮要求"
	target, run := target{a.selected, op.id}, op.run
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 3*time.Second)
		defer cancel()
		a.post(target, steerReply{run.Steer(ctx, text)})
	}()
}

func (a *app) submit(index int) {
	v := a.views[index]
	if v.op != nil {
		switch {
		case v.op.saveReady && !v.op.saving && v.status == "待保存":
			a.save(target{index, v.op.id}, v)
			return
		case v.status == "可继续" || v.status == "原进程占用":
			a.resume(v)
			return
		}
	}
	if !v.editable() {
		return
	}
	input := v.draft.text()
	if a.coding() && strings.HasPrefix(input, "!") && strings.TrimSpace(input[1:]) == "" {
		return
	}
	if strings.TrimSpace(input) == "" {
		if v.op == nil && v.ready && len(v.queue) > 0 {
			a.next(index)
		}
		return
	}
	v.resetRecall()
	v.draft, v.notice, v.cleared = composer{}, "", ""
	if v.op != nil || v.creating || len(v.queue) > 0 {
		v.queue = append(v.queue, input)
		return
	}
	a.start(index, input)
}

func (a *app) next(index int) {
	v := a.views[index]
	input := v.queue[0]
	v.queue = v.queue[1:]
	a.start(index, input)
}

func (a *app) start(index int, input string) {
	v := a.views[index]
	if v.session == nil {
		v.ready, v.creating, v.sendOnLoad, v.status = false, true, input, "创建中"
		go a.loadSession(index, v.id)
		return
	}
	if v.title == "" {
		v.title = conversationTitle(input)
	}
	v.updated = time.Now()
	ctx, cancel := context.WithCancel(a.ctx)
	id := v.session.NewRunID()
	v.op = &operation{id: id, input: input, startCancel: cancel, started: time.Now()}
	v.status = "启动中"
	target := target{index, id}
	session := v.session
	req := a.cfg.Request
	if a.coding() && strings.HasPrefix(input, "!") {
		req.Model = "terminal-shell"
		req.Tools = []sdk.ToolRef{"command"}
		req.Instruction = input
	} else if v.permission == planOnly {
		req.Instruction += " 当前会话为计划模式。只能读取文件、搜索和提供方案，禁止修改文件或执行命令。"
	}
	req.ID, req.Input = id, sdk.UserMessage{Text: input}
	go func() {
		for update := range a.services.start(session, ctx, req) {
			if !a.post(target, update) {
				return
			}
		}
	}()
}

func (a *app) stop(v *view) {
	op := v.op
	if op == nil || op.saveReady || op.cancelRequested || (op.startCancel == nil && op.run == nil) {
		return
	}
	op.cancelRequested = true
	if !op.unknown {
		v.status = "取消中"
	}
	target := target{a.selected, op.id}
	if op.startCancel != nil {
		op.startCancel()
	}
	if op.run != nil {
		a.cancelRun(target, op)
		if op.unknown {
			a.waitRun(target, op)
		}
	}
}

func (a *app) post(target target, value any) bool {
	select {
	case a.inbox <- notification{target, value}:
		return true
	case <-a.ctx.Done():
		return false
	}
}

func (a *app) apply(n notification) {
	if reply, ok := n.value.(sessionListReply); ok {
		if a.picker == reply.picker {
			a.picker.loading, a.picker.err, a.picker.saved = false, reply.err, reply.saved
		}
		return
	}
	v := a.views[n.index]
	switch value := n.value.(type) {
	case mentionReply:
		v.applyMention(value)
		return
	case steerReply:
		if n.id == v.steering {
			v.steering = ""
			if value.err == nil {
				v.resetRecall()
				v.draft, v.notice, v.cleared = composer{}, "", ""
				if v.op != nil && v.op.id == n.id && v.op.terminal == nil {
					v.notice = "本轮已接收补充要求"
				}
			} else {
				v.notice = "未能补充本轮，已保留草稿"
			}
		}
		return
	case outputReply:
		if v.reader == value.reader {
			v.reader.content = value.content
			v.reader.err = value.err
			v.reader.loading = false
		}
		return
	case olderReply:
		v.prepend(value)
		return
	case historyReply:
		if value.err != nil {
			v.status = "历史不可用"
			if v.creating {
				v.ready, v.status = true, "创建失败"
				if v.sendOnLoad != "" {
					v.restoreInput(v.sendOnLoad)
				}
			}
			v.creating, v.sendOnLoad = false, ""
		} else {
			v.session, v.history, v.firstVersion, v.status = value.session, value.blocks, value.first, "核对中"
			v.wrappedWidth = 0
		}
		return
	case pendingReply:
		send := v.sendOnLoad
		v.creating, v.sendOnLoad = false, ""
		a.showPending(n.index, v, value)
		if send != "" && !a.exiting {
			if v.op == nil {
				a.start(n.index, send)
			} else {
				v.restoreInput(send)
			}
		}
		return
	}
	op := v.op
	if op == nil || op.id != n.id {
		return
	}
	switch value := n.value.(type) {
	case sdk.StartUpdate:
		if value.RunID == n.id && op.startCancel != nil {
			a.admission(n.target, v, value)
		}
	case sdk.Event:
		if value.RunID == n.id && op.terminal == nil {
			op.observe(value)
		}
	case observationResumed:
		op.reconnecting = false
	case observationEnded:
		if op.terminal == nil {
			op.interrupted, op.reconnecting = true, false
		}
	case waitReply:
		a.finish(n.target, v, value)
	case saveReply:
		if !op.saving {
			return
		}
		if errors.Is(value.err, sdk.ErrSessionResultUnavailable) || errors.Is(value.err, sdk.ErrSessionContent) {
			op.saving, op.saveReady, v.status = false, false, "待核对"
			return
		}
		if value.err != nil || value.receipt.RunID != op.id {
			op.saving, v.status = false, "待保存"
			return
		}
		var outcome sdk.RunOutcome
		if value.turn != nil {
			v.history = append(v.history, turnBlocks(value.turn.Messages, value.turn.Outcome, value.turn.Stop)...)
			outcome = value.turn.Outcome
		} else {
			v.history = append(v.history, op.final...)
			outcome = op.terminal.Outcome
		}
		v.wrappedWidth = 0
		v.status, v.op = outcomeLabel(outcome), nil
		if len(v.draft.draft) == 0 {
			v.notice = ""
		}
		if !a.exiting && outcome == sdk.Succeeded && !op.cancelRequested && len(v.queue) > 0 {
			a.next(n.index)
		}
	case cancelReply:
		if op.terminal == nil {
			if value.err != nil {
				if !op.unknown {
					v.status = "取消请求失败"
				}
				op.cancelRequested, op.cancelSent = false, false
			} else if op.unknown {
				v.status = "取消中"
				a.waitRun(n.target, op)
			}
		}
	}
}

func (a *app) admission(target target, v *view, update sdk.StartUpdate) {
	op := v.op
	if op.recovered {
		a.resumeUpdate(target, v, update)
		return
	}
	if update.Phase != sdk.StartResolved {
		if !op.cancelRequested {
			switch update.Phase {
			case sdk.StartQueued:
				if v.status == "启动中" {
					v.status = "排队中"
				}
			case sdk.StartAdmitting:
				if v.status == "启动中" || v.status == "排队中" {
					v.status = "受理中"
				}
			}
		}
		return
	}
	op.startCancel()
	op.startCancel = nil
	if update.Err != nil {
		if errors.Is(update.Err, sdk.ErrStartOutcomeUnknown) || errors.Is(update.Err, sdk.ErrSessionResultUnavailable) {
			a.checkAdmission(target, v)
			return
		}
		v.restoreInput(op.input)
		v.op = nil
		if a.exiting && errors.Is(update.Err, context.Canceled) {
			v.unsent = true
		}
		switch {
		case errors.Is(update.Err, sdk.ErrSessionHistoryLimit):
			v.status = "历史超出输入上限"
		case errors.Is(update.Err, sdk.ErrSessionCapacity):
			v.status = "会话容量已满"
		case errors.Is(update.Err, sdk.ErrScheduleQueueFull):
			v.status = "队列已满"
		case errors.Is(update.Err, sdk.ErrScheduleQueueTimeout), errors.Is(update.Err, context.DeadlineExceeded):
			v.status = "等待超时"
		case errors.Is(update.Err, context.Canceled):
			v.status = "等待已取消"
		default:
			v.status = "启动失败"
		}
		return
	}
	if update.Run == nil || update.Run.ID() != target.id {
		a.checkAdmission(target, v)
		return
	}
	op.run = update.Run
	v.status = "运行中"
	if op.cancelRequested {
		v.status = "取消中"
		a.cancelRun(target, op)
	}
	if a.exiting {
		return
	}
	a.observeRun(target, op)
	a.waitRun(target, op)
}

func (a *app) checkAdmission(target target, v *view) {
	op := v.op
	op.unknown, v.status = true, "受理待核对"
	op.run = a.cfg.Client.Run(op.id)
	if op.cancelRequested {
		a.cancelRun(target, op)
	}
	a.waitRun(target, op)
}

func (a *app) observeRun(target target, op *operation) {
	ctx, cancel := context.WithCancel(a.ctx)
	op.observeCancel = cancel
	run, reconnecting := op.run, op.reconnecting
	go func() {
		defer cancel()
		stream, err := a.services.observe(run, ctx)
		if err != nil {
			a.post(target, observationEnded{})
			return
		}
		defer stream.Close()
		if reconnecting && !a.post(target, observationResumed{}) {
			return
		}
		for {
			event, err := stream.Recv()
			if err != nil {
				if !errors.Is(err, io.EOF) && ctx.Err() == nil {
					a.post(target, observationEnded{})
				}
				return
			}
			if !a.post(target, event) {
				return
			}
		}
	}()
}

func (a *app) waitRun(target target, op *operation) {
	if op.waiting {
		return
	}
	op.waiting = true
	run := op.run
	go func() {
		result, err := a.services.wait(run, a.ctx)
		a.post(target, waitReply{result, err})
	}()
}

func (a *app) cancelRun(target target, op *operation) {
	if op.cancelSent {
		return
	}
	op.cancelSent = true
	run := op.run
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 3*time.Second)
		defer cancel()
		a.post(target, cancelReply{a.services.cancel(run, ctx)})
	}()
}

func (a *app) finish(target target, v *view, reply waitReply) {
	op := v.op
	op.waiting = false
	if op.terminal != nil {
		return
	}
	if reply.err != nil || reply.result.RunID != op.id {
		if !op.unknown {
			v.status = "结果待核对"
		}
		return
	}
	op.terminal = &reply.result
	op.saveReady = true
	op.final = turnBlocks(reply.result.Messages, reply.result.Outcome, reply.result.Stop)
	if summary := op.summary(time.Now()); summary != "" {
		op.final = append(op.final, block{kind: infoBlock, text: summary})
	}
	op.preview, op.interrupted, op.truncated = nil, false, false
	if op.observeCancel != nil {
		op.observeCancel()
	}
	a.save(target, v)
}

func (a *app) save(target target, v *view) {
	v.op.saving, v.status = true, "保存中"
	session := v.session
	readTurn := v.op.terminal == nil
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
		defer cancel()
		receipt, err := a.services.commit(session, ctx, target.id)
		reply := saveReply{receipt: receipt, err: err}
		if err == nil && readTurn {
			turn, err := session.ReadTurn(ctx, receipt.Version)
			reply.turn, reply.err = &turn, err
		}
		a.post(target, reply)
	}()
}

func outcomeLabel(outcome sdk.RunOutcome) string {
	switch outcome {
	case sdk.Succeeded:
		return "已完成"
	case sdk.Cancelled:
		return "已取消"
	case sdk.TimedOut:
		return "运行超时"
	case sdk.BudgetExceeded:
		return "预算已用尽"
	case sdk.ToolOutcomeUnknown:
		return "工具结果待核对"
	default:
		return "运行失败"
	}
}
