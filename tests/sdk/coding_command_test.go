//go:build darwin || linux

package superagent_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shubolab/superagent"
)

// Lose the live response only after the original command receipt is durable.
type lostCommandReply struct {
	superagent.Tool
	superagent.ReceiptProvider
}

func (m lostCommandReply) Invoke(ctx context.Context, req superagent.ToolRequest) (superagent.ToolResult, error) {
	result, err := m.Tool.Invoke(ctx, req)
	if err == nil && req.CallID == "short" {
		return superagent.ToolResult{}, errors.New("lost command response")
	}
	return result, err
}

func TestCodingCommandRawBudgetAfterReceiptRecovery(t *testing.T) {
	testCodingCommand(t, true, true)
}

func TestCodingCommandObservation(t *testing.T) {
	t.Run("default", func(t *testing.T) { testCodingCommand(t, false, false) })
	t.Run("preview", func(t *testing.T) { testCodingCommand(t, true, false) })
}

func testCodingCommand(t *testing.T, preview, loseReply bool) {
	ctx := hostContext(t, "alice")
	root := t.TempDir()
	workspace := superagent.EnvironmentRequirement{Ref: "local", Workspace: "project"}
	approvals := make(chan superagent.CallID, 4)
	env, tools, err := superagent.NewCodingWorkspace(superagent.CodingConfig{
		Root: t.TempDir(), Workspace: workspace.Workspace, CommandTimeout: 2 * time.Second, MaxConcurrentReads: 1, Preview: preview,
		Approve: func(_ context.Context, _ superagent.RunID, id superagent.CallID, _ superagent.ToolRef, _ string) bool {
			approvals <- id
			return true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	binding := tools["command"]
	tool, err := superagent.NewLocalReceiptTool(filepath.Join(root, "receipts"), binding.Tool)
	if err != nil {
		t.Fatal(err)
	}
	binding.Tool = tool
	if loseReply {
		binding.Tool = lostCommandReply{tool, tool.(superagent.ReceiptProvider)}
	}
	store, err := superagent.NewLocalRetainedArtifactStore(superagent.LocalArtifactConfig{
		Directory: filepath.Join(root, "artifacts"), MaxArtifactBytes: 16, MaxStoredBytes: 64, MaxArtifacts: 4, MaxPageBytes: 16, Retention: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := hostConfig(modelFunc(func(_ context.Context, req superagent.ModelRequest) (superagent.ModelStream, error) {
		if req.Step == 1 {
			return scripted(searchCompleted("",
				superagent.ModelToolCall{CallID: "empty", Tool: "command", Arguments: []byte(`{"argv":["/usr/bin/printf","%s",""]}`)},
				superagent.ModelToolCall{CallID: "short", Tool: "command", Arguments: []byte(`{"argv":["/usr/bin/printf","abc"]}`)},
				superagent.ModelToolCall{CallID: "limited", Tool: "command", Arguments: []byte(`{"argv":["/usr/bin/printf","123456"]}`)},
			)), nil
		}
		return scripted(completed("done")), nil
	}))
	cfg.LocalArtifacts = store
	cfg.LocalEnvironments = map[superagent.EnvironmentRef]superagent.EnvironmentProvider{workspace.Ref: env}
	cfg.LocalTools = map[superagent.ToolRef]superagent.LocalToolBinding{"command": binding}
	rc := cfg.LocalRunners["main"]
	rc.Recovery = &superagent.RecoveryConfig{Directory: filepath.Join(root, "runs"), BindingVersion: "v1", ReconcileTimeout: time.Second, Takeover: &superagent.TakeoverConfig{LeaseDuration: time.Second}}
	rc.AllowedTools = map[superagent.SubjectID]map[superagent.ToolRef]superagent.ToolPermission{"alice": {"command": {Environment: workspace, ReadPrefix: ".", AllowWorkspaceWrite: true, AllowArtifacts: true}}}
	rc.DefaultBudget.MaxModelRequests = pointer(uint64(2))
	rc.DefaultBudget.MaxToolRequests = pointer(uint64(3))
	rc.DefaultBudget.MaxToolScanBytes = pointer(uint64(1024))
	rc.DefaultBudget.MaxToolRawOutputBytes = pointer(uint64(5))
	rc.DefaultBudget.MaxOutputBytes = pointer(uint64(16 << 10))
	rc.BudgetCaps = rc.DefaultBudget
	cfg.LocalRunners["main"] = rc

	req := request("budget")
	req.Takeover, req.Recoverable = true, true
	req.Tools = []superagent.ToolRef{"command"}
	req.Environment = &workspace
	run := start(t, ctx, newClient(t, cfg), req)
	stream := observeRun(t, ctx, run)
	result := wait(t, ctx, run, superagent.Succeeded)
	events := allRunEvents(t, stream)
	if len(events) != 10 || events[1].Message == nil || len(events[1].Message.Calls) != 3 {
		t.Fatalf("unexpected event sequence: %+v", events)
	}
	if len(result.Messages) != 6 || len(approvals) != 3 {
		t.Fatalf("expected exactly three commands: %+v", result.Messages)
	}
	for i, want := range []string{"", "abc", "12"} {
		got := result.Messages[i+2].Tool.Result
		if got.Usage == nil || got.Usage.RawOutputBytes == nil || *got.Usage.RawOutputBytes != uint64(len(want)) ||
			got.Completion == nil || len(got.Completion.Artifacts) != 1 || !strings.HasSuffix(got.Completion.Content, "\n"+want) {
			t.Fatalf("command %d: %+v, completion=%+v, usage=%+v", i, got, got.Completion, got.Usage)
		}
		proposed, dispatched, settled := events[1].Message.Calls[i], events[2+2*i].Tool, events[3+2*i].Tool
		var target, summary string
		// 替换过执行器的同名工具不能继承预览权限。
		if preview && !loseReply {
			target = []string{`/usr/bin/printf %s ""`, "/usr/bin/printf abc", "/usr/bin/printf 123456"}[i]
			summary = strings.TrimSpace(got.Completion.Content)
		}
		if dispatched == nil || settled == nil || proposed.Target != target || dispatched.Target != target ||
			settled.Target != target || proposed.Preview != "" || dispatched.Preview != "" || settled.Preview != summary {
			t.Fatalf("unexpected previews: proposed=%+v dispatched=%+v completed=%+v", proposed, dispatched, settled)
		}
		page, err := run.ReadArtifact(ctx, got.Completion.Artifacts[0], 0, 16)
		if err != nil || !page.EOF || string(page.Content) != want {
			t.Fatalf("command %d: got %+v, %v", i, page, err)
		}
		if (i == 2) != (got.Completion.Outcome == superagent.ToolFailed) {
			t.Fatalf("command %d: outcome=%v", i, got.Completion.Outcome)
		}
	}
}
