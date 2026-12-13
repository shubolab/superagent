package environment

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shubolab/superagent/internal/contract"
	"github.com/shubolab/superagent/internal/durable"
)

// CodingConfig 限定单个本地工作区。命令具有本机账户权限，仅用于受信任项目。
type CodingConfig struct {
	// Root 是宿主指定的绝对路径。
	Root string
	// Workspace 是执行器授权的工作区别名。
	Workspace contract.WorkspaceRef
	// Approve 每次写入或启动进程前接收操作详情，缺省拒绝。
	Approve func(ctx context.Context, run contract.RunID, call contract.CallID, tool contract.ToolRef, detail string) bool
	// ApproveCommands 可选，合并同一次回复中连续的命令，按原顺序返回逐条决定。
	// 不设置时仍逐条调用 Approve。单条命令与文件写入始终使用 Approve。
	ApproveCommands func(ctx context.Context, run contract.RunID, commands [][]string) []bool
	// CommandTimeout 单独限制一次命令的执行时间。
	CommandTimeout time.Duration
	// MaxConcurrentReads 限制同时占用工作区的工具数量。
	MaxConcurrentReads int
	// MaxQueuedReads 限制等待工作区名额的工具数量，0 表示不排队。
	MaxQueuedReads int
	// Preview 允许 Observe 展示操作目标和结果摘要，可能包含命令参数及输出，仅供可信观察者使用。
	Preview bool
}

type codingWorkspace struct {
	*Local
	cfg CodingConfig
}

type codingCall struct {
	ctx       context.Context
	req       contract.ToolRequest
	workspace *codingWorkspace
	grant     *grant
}

var errRejected = errors.New("用户未授权本次操作")

// NewCoding 在同一工作区授权和扫描预算内提供编程工具。
func NewCoding(cfg CodingConfig) (contract.EnvironmentProvider, map[contract.ToolRef]contract.LocalToolBinding, error) {
	if cfg.CommandTimeout <= 0 || cfg.MaxConcurrentReads <= 0 {
		return nil, nil, contract.ErrInvalidConfiguration
	}
	const scan = 8 << 20
	local, err := NewLocalWithOptions(map[contract.WorkspaceRef]WorkspaceConfig{
		cfg.Workspace: {Root: cfg.Root, ReadPrefixes: []string{"."}},
	}, ReadOptions{MaxScanBytes: scan, MaxConcurrentReads: cfg.MaxConcurrentReads, MaxQueuedReads: cfg.MaxQueuedReads})
	if err != nil {
		return nil, nil, err
	}
	w := &codingWorkspace{Local: local, cfg: cfg}
	bindings := make(map[contract.ToolRef]contract.LocalToolBinding)
	for name, def := range codingTools {
		spec := contract.ToolSpec{
			Description: def.description, InputSchema: def.schema(), NeedsReadAccess: true,
			NeedsWorkspaceWrite: def.write, NeedsArtifactOutput: def.command,
			Limits: contract.ToolLimits{MaxScanBytes: scan, MaxResultBytes: 64 << 10},
		}
		if def.command {
			spec.Limits.MaxRawOutputBytes = 1 << 20
		}
		bindings[name] = contract.LocalToolBinding{Spec: spec, Tool: w, Prepare: func(raw json.RawMessage) (string, error) {
			args, err := parseCoding(name, raw)
			return args.Path, err
		}}
	}
	return w, bindings, nil
}

func (w *codingWorkspace) FencesWorkspace(ref contract.WorkspaceRef) bool {
	return ref == w.cfg.Workspace
}

// 这里只发布当前授权中已经批准的操作。磁盘修改或启动进程时仍由 Mesh 核对持有者。
func (w *codingWorkspace) PublishWorkspace(ctx context.Context, scope contract.CallScope, ref contract.EnvironmentGrantRef, data []byte) error {
	if !contract.HasWorkspacePublication(ctx, scope, ref) || expired(ctx, scope.Run) {
		return contract.ErrAccessDenied
	}
	w.mu.Lock()
	_, g := w.findGrant(scope, ref)
	if g == nil || g.publish == nil || string(data) != string(scope.CallID) {
		w.mu.Unlock()
		return contract.ErrAccessDenied
	}
	publish := g.publish
	g.publish = nil
	w.mu.Unlock()
	return publish()
}

func (c *codingCall) requireApproval(detail string) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	if !c.approve(detail) {
		return errRejected
	}
	return c.ctx.Err()
}

func (c *codingCall) publish(publish func() error) error {
	w, req := c.workspace, c.req
	if err := c.ctx.Err(); err != nil {
		return err
	}
	w.mu.Lock()
	c.grant.publish = publish
	w.mu.Unlock()
	return contract.PublishToolFile(c.ctx, req, c.grant.scope.Path, []byte(req.CallID))
}

func (w *codingWorkspace) Invoke(ctx context.Context, req contract.ToolRequest) (contract.ToolResult, error) {
	key, ok := contract.InvocationReceiptKey(ctx)
	args, err := parseCoding(req.Tool, req.Arguments)
	if err != nil || !ok || key.RunID != req.RunID || key.CallID != req.CallID || key.Tool != req.Tool ||
		key.Workspace != w.cfg.Workspace || key.Fingerprint != durable.ToolFingerprint(req, args.Path) {
		return contract.ToolResult{}, contract.ErrAccessDenied
	}
	w.mu.Lock()
	var g *grant
	for _, run := range w.runs {
		if candidate := run.grants[req.EnvironmentGrant]; candidate != nil {
			g = candidate
			break
		}
	}
	w.mu.Unlock()
	limits := req.Limits
	limits.MaxRawOutputBytes = 0 // 产物额度由独立的存储授权管理。
	if g == nil || g.scope.Run.RunID != key.RunID || g.scope.Run.Subject != key.Subject || g.scope.Run.Runner != key.Runner ||
		g.scope.Run.Epoch != key.AdmissionEpoch || g.scope.Tool != req.Tool || g.scope.CallID != req.CallID ||
		g.scope.Limits != limits || g.file != args.Path || expired(ctx, g.scope.Run) {
		return contract.ToolResult{}, contract.ErrAccessDenied
	}
	c := codingCall{ctx: ctx, req: req, workspace: w, grant: g}
	var content string
	var artifacts []contract.ArtifactRef
	if req.Limits.MaxResultBytes < 1024 {
		err = errors.New("剩余回执预算不足，操作未开始")
	} else {
		switch req.Tool {
		case "read":
			content, err = c.read(args)
		case "list", "glob", "grep":
			content, err = c.search(args)
		case "create", "edit", "patch":
			content, err = c.change(args)
		case "command", "git_status", "git_diff":
			content, artifacts, err = c.command(args.Argv)
		}
	}
	result := contract.ToolResult{RunID: req.RunID, CallID: req.CallID, State: contract.ToolExecutionKnown,
		Completion: &contract.ToolCompletion{Outcome: contract.ToolSucceeded, Content: content, Artifacts: artifacts}}
	if err != nil {
		code := "operation_failed"
		result.Completion.Outcome = contract.ToolFailed
		switch {
		case errors.Is(err, errRejected):
			code = "approval_denied"
		case errors.Is(err, contract.ErrArtifactOutputLimit):
			code = "artifact_output_limit"
		case errors.Is(err, contract.ErrReadLimit):
			code = "scan_limit"
		case errors.Is(err, context.Canceled):
			code = "cancelled"
			result.Completion.Outcome = contract.ToolCancelled
		case errors.Is(err, context.DeadlineExceeded):
			code = "command_timeout"
		}
		result.Reason = &contract.ToolReason{Code: code, Message: clipUTF8(err.Error(), 256)}
	}
	// 给执行标识和实际扫描计量留出空间，不把超长结果误报为一次未知写入。
	if encoded, _ := json.Marshal(result); uint64(len(encoded))+80 > req.Limits.MaxResultBytes {
		result.Completion.Content = "内容超过剩余回执额度。请缩小查询范围或查看输出产物。"
	}
	return result, nil
}

func clipUTF8(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
