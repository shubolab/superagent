package environment

import (
	"context"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
)

func TestBatchApprovalScope(t *testing.T) {
	calls := []contract.ModelToolCall{
		{Tool: "command", CallID: "a", Arguments: []byte(`{"argv":["go","version"]}`)},
		{Tool: "git_status", CallID: "b", Arguments: []byte(`{}`)},
		{Tool: "edit", CallID: "c"},
		{Tool: "command", CallID: "d", Arguments: []byte(`{"argv":["go","version"]}`)},
	}
	n, singles := 0, 0
	w := &codingWorkspace{cfg: CodingConfig{
		ApproveCommands: func(ctx context.Context, run contract.RunID, commands [][]string) []bool {
			n++
			if tools := ApprovalTools(ctx); len(tools) != 2 || tools[0] != "command" || tools[1] != "git_status" {
				t.Fatalf("wrong command kinds: %v", tools)
			}
			if run != "r" || len(commands) != 2 || commands[0][0] != "go" || commands[1][0] != "git" {
				t.Fatalf("wrong batch: %v", commands)
			}
			return []bool{true, true}
		},
		Approve: func(context.Context, contract.RunID, contract.CallID, contract.ToolRef, string) bool {
			singles++
			return false
		},
	}}
	check := func(ctx context.Context, run contract.RunID, call contract.ModelToolCall) bool {
		c := codingCall{ctx: ctx, workspace: w, req: contract.ToolRequest{RunID: run, CallID: call.CallID, Tool: call.Tool, Arguments: call.Arguments}}
		return c.approve("check")
	}
	ctx := WithCommandBatch(t.Context(), "r", calls)
	if !check(ctx, "r", calls[0]) || check(ctx, "r", calls[0]) || check(ctx, "other", calls[1]) {
		t.Fatal("decision escaped its exact run and call")
	}
	changed := calls[1]
	changed.Arguments = []byte(`{"path":"different"}`)
	if check(ctx, "r", changed) || !check(ctx, "r", calls[1]) || check(ctx, "r", calls[3]) || n != 1 || singles != 1 {
		t.Fatalf("unexpected reuse across argument or file boundary (%d groups, %d singles)", n, singles)
	}
	// 恢复时新建的批次不能使用上个进程中尚未用掉的决定。
	recovered := WithCommandBatch(t.Context(), "r", calls[1:])
	if check(recovered, "r", calls[1]) || singles != 2 {
		t.Fatal("recovery used an earlier approval")
	}
	w.cfg.ApproveCommands = func(context.Context, contract.RunID, [][]string) []bool { return []bool{true} }
	short := WithCommandBatch(t.Context(), "r", calls)
	if check(short, "r", calls[0]) || check(short, "r", calls[1]) {
		t.Fatal("incomplete choices approved a command")
	}
}
