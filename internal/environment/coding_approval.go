package environment

import (
	"bytes"
	"context"
	"slices"
	"sync"

	"github.com/shubolab/superagent/internal/contract"
)

type commandBatchKey struct{}
type approvalToolsKey struct{}

// ApprovalTools 返回当前批量审批中每条命令的工具名，顺序与 ApproveCommands 收到的参数一致。
func ApprovalTools(ctx context.Context) []contract.ToolRef {
	tools, _ := ctx.Value(approvalToolsKey{}).([]contract.ToolRef)
	return tools
}

// 一份批次只活在一次模型回复的串行派发栈中，不写入检查点。
type commandBatch struct {
	run       contract.RunID
	calls     []contract.ModelToolCall
	mu        sync.Mutex
	workspace *codingWorkspace
	decisions map[contract.CallID]bool
}

// WithCommandBatch 只共享当前剩余的执行计划。每条调用仍要独立检查授权、额度和租约。
func WithCommandBatch(ctx context.Context, run contract.RunID, calls []contract.ModelToolCall) context.Context {
	if len(calls) < 2 {
		return ctx
	}
	return context.WithValue(ctx, commandBatchKey{}, &commandBatch{run: run, calls: calls})
}

func (c *codingCall) approve(detail string) bool {
	cfg, req := c.workspace.cfg, c.req
	b, _ := c.ctx.Value(commandBatchKey{}).(*commandBatch)
	if b != nil && cfg.ApproveCommands != nil && codingTools[req.Tool].command {
		if allow, grouped := b.approve(c); grouped {
			return allow
		}
	}
	return cfg.Approve != nil && cfg.Approve(c.ctx, req.RunID, req.CallID, req.Tool, detail)
}

func (b *commandBatch) approve(c *codingCall) (allow, grouped bool) {
	req := c.req
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.run != req.RunID || b.workspace != nil && b.workspace != c.workspace {
		return false, true
	}
	i := slices.IndexFunc(b.calls, func(call contract.ModelToolCall) bool { return call.CallID == req.CallID })
	if i < 0 || b.calls[i].Tool != req.Tool || !bytes.Equal(b.calls[i].Arguments, req.Arguments) {
		return false, true
	}
	// 匹配后立即移除本条及此前未派发的项，同一份允许不能二次消费。
	remaining := b.calls[i:]
	b.calls = remaining[1:]
	if allow, ok := b.decisions[req.CallID]; ok {
		delete(b.decisions, req.CallID)
		return allow, true
	}
	var commands [][]string
	var tools []contract.ToolRef
	for _, next := range remaining {
		if !codingTools[next.Tool].command {
			break
		}
		args, err := parseCoding(next.Tool, next.Arguments)
		if err != nil {
			break
		}
		commands = append(commands, args.Argv)
		tools = append(tools, next.Tool)
	}
	if len(commands) < 2 {
		return false, false
	}
	b.workspace = c.workspace
	ctx := context.WithValue(c.ctx, approvalToolsKey{}, tools)
	choices := c.workspace.cfg.ApproveCommands(ctx, req.RunID, commands)
	b.decisions = make(map[contract.CallID]bool, len(commands)-1)
	valid := len(choices) == len(commands) && c.ctx.Err() == nil
	for i := 1; i < len(commands); i++ {
		b.decisions[remaining[i].CallID] = valid && choices[i]
	}
	return valid && choices[0], true
}
