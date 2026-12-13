package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	sdk "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/internal/contract"
)

// shellCommand 只拟出本轮用户指定的命令。审批、执行、计量与恢复仍由原有工具链负责。
type shellCommand struct{}

func (shellCommand) Generate(ctx context.Context, req sdk.ModelRequest) (sdk.ModelStream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if req.Model != "terminal-shell" || req.RunID == "" || len(req.Tools) != 1 || req.Tools[0].Ref != "command" ||
		(req.Step != 1 && req.Step != 2) {
		return nil, sdk.ErrInvalidRequest
	}
	// Instruction 由终端在启动时固定，不能把历史或后续追加的用户消息解释成新命令。
	command, ok := strings.CutPrefix(req.Instruction, "!")
	if !ok || !utf8.ValidString(command) || strings.ContainsRune(command, 0) || strings.TrimSpace(command) == "" {
		return nil, sdk.ErrInvalidRequest
	}
	i := len(req.Messages) - 1
	if req.Step == 2 {
		i -= 2
	}
	if i < 0 || req.Messages[i].User == nil || req.Messages[i].User.Text != req.Instruction ||
		req.Messages[i].Assistant != nil || req.Messages[i].Tool != nil {
		return nil, sdk.ErrInvalidRequest
	}
	for _, m := range req.Messages[:i] {
		if m.Tool != nil && m.Tool.Result.RunID == req.RunID {
			return nil, sdk.ErrInvalidRequest
		}
	}
	raw, err := json.Marshal(map[string][]string{"argv": {"/bin/sh", "-c", command}})
	if err != nil {
		return nil, err
	}
	id := sdk.CallID("shell_" + contract.HashBytes([]byte(req.RunID))[:32])
	if req.Step == 1 {
		call := sdk.ModelToolCall{CallID: id, Tool: "command", Arguments: raw}
		return &shellReply{ctx: ctx, reply: &sdk.ModelReply{Finish: sdk.ModelFinishToolCalls, ToolCalls: []sdk.ModelToolCall{call}}}, nil
	}

	m, t := req.Messages[i+1], req.Messages[i+2]
	if m.Assistant == nil || m.User != nil || m.Tool != nil || len(m.Assistant.ToolCalls) != 1 ||
		t.Tool == nil || t.User != nil || t.Assistant != nil || t.Tool.Tool != "command" {
		return nil, sdk.ErrInvalidRequest
	}
	call, result := m.Assistant.ToolCalls[0], t.Tool.Result
	if call.CallID != id || call.Tool != "command" || !bytes.Equal(call.Arguments, raw) ||
		!contract.ValidToolResult(result, req.RunID, id) || result.State == sdk.ToolExecutionUnknown {
		return nil, sdk.ErrInvalidRequest
	}
	text := "命令已完成。"
	switch {
	case result.Reason != nil && result.Reason.Code == "approval_denied":
		text = "已拒绝命令。"
	case result.State == sdk.ToolExecutionNotExecuted:
		text = "命令未执行。"
	case result.Completion.Outcome == sdk.ToolFailed:
		text = "命令执行失败。"
	case result.Completion.Outcome == sdk.ToolCancelled:
		text = "命令已取消。"
	}
	return &shellReply{ctx: ctx, reply: &sdk.ModelReply{Finish: sdk.ModelFinishStop, Text: text}}, nil
}

type shellReply struct {
	ctx    context.Context
	reply  *sdk.ModelReply
	closed atomic.Bool
}

func (s *shellReply) Recv() (sdk.ModelEvent, error) {
	if s.closed.Load() {
		return sdk.ModelEvent{}, sdk.ErrStreamClosed
	}
	if err := s.ctx.Err(); err != nil {
		return sdk.ModelEvent{}, err
	}
	if s.reply == nil {
		return sdk.ModelEvent{}, io.EOF
	}
	reply := s.reply
	s.reply = nil
	return sdk.ModelEvent{Kind: sdk.ModelCompleted, Reply: reply}, nil
}

func (s *shellReply) Close() error {
	s.closed.Store(true)
	return nil
}
