package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/shubolab/superagent/internal/contextview"
	"github.com/shubolab/superagent/internal/contract"
)

type compactSessionModel struct {
	*recoveryFixture
	onSummary func(contract.RunID) error
}

func (m compactSessionModel) MeasureInput(_ context.Context, req contract.ModelRequest) (contract.InputTokenMeasurement, error) {
	tokens := uint64(32)
	for _, msg := range req.Messages {
		if msg.Assistant != nil && msg.Assistant.Text == "prior evidence" {
			tokens += 800
		}
	}
	if req.Step == 3 {
		m.stopAt("batch-committed")
	}
	return contract.InputTokenMeasurement{Tokens: tokens, Kind: contract.MeasurementExact, ProfileVersion: "fixture", InputDigest: "input"}, nil
}

func (m compactSessionModel) Generate(_ context.Context, req contract.ModelRequest) (contract.ModelStream, error) {
	m.append("models", req)
	reply := &contract.ModelReply{Finish: contract.ModelFinishStop}
	switch {
	case len(req.Tools) == 0:
		m.stopAt("summary-in-flight")
		if m.onSummary != nil {
			if err := m.onSummary(req.RunID); err != nil {
				return nil, err
			}
		}
		var sources []contextview.SummarySource
		if json.Unmarshal([]byte(req.Messages[0].User.Text), &sources) != nil || len(sources) != 1 || sources[0].Original != "prior evidence" {
			return nil, contract.ErrInvalidRequest
		}
		raw, _ := json.Marshal([]contract.ContextSummaryEntry{{Section: "decisions", Text: "summary", Sources: []contract.ContextSourceRef{sources[0].Ref}}})
		reply.Text = string(raw)
		reply.Usage = &contract.Usage{InputTokens: 17, OutputTokens: 7}
	case req.Step == 1:
		reply.Text = "prior evidence"
	case req.Step == 2:
		reply.Finish = contract.ModelFinishToolCalls
		reply.ToolCalls = []contract.ModelToolCall{{Tool: "tool", CallID: "once", Arguments: json.RawMessage(`{}`)}}
	case req.Step == 3:
		if len(req.Context.Summary) != 1 || len(req.Context.Summary[0].Sources) != 1 {
			return nil, contract.ErrInvalidRequest
		}
		args, _ := json.Marshal(map[string]any{"ref": req.Context.Summary[0].Sources[0], "offset": 0, "max_bytes": 64})
		reply.Finish = contract.ModelFinishToolCalls
		reply.ToolCalls = []contract.ModelToolCall{{Tool: "source", CallID: "lookup", Arguments: args}}
	default:
		reply.Text = "done"
	}
	return &completionStream{reply}, nil
}

func compactSession(t *testing.T, ctx context.Context, root, point string) *Session {
	t.Helper()
	f := &recoveryFixture{root: root, barrier: point}
	model := &compactSessionModel{recoveryFixture: f}
	cfg := sessionTestMeshConfig(t, root, "v1", time.Minute, model, deliveryTool(func(_ context.Context, req contract.ToolRequest) (contract.ToolResult, error) {
		f.append("effects", req.CallID)
		f.stopAt("missing-receipt")
		return contract.ToolResult{RunID: req.RunID, CallID: req.CallID, State: contract.ToolExecutionKnown,
			Completion: &contract.ToolCompletion{Outcome: contract.ToolSucceeded, Content: "original result"}}, nil
	}))
	source := NewContextSourceTool()
	var err error
	source.Tool, err = NewLocalReceiptTool(filepath.Join(root, "receipts"), source.Tool)
	if err != nil {
		t.Fatal(err)
	}
	cfg.LocalTools["source"] = source
	rc := cfg.LocalRunners["main"]
	rc.AllowedTools["owner"]["source"] = contract.ToolPermission{}
	rc.ContextPolicies = map[contract.ModelRef]contract.ModelContextPolicy{"chat": {
		MaxOutputTokens: 24, Compaction: &contract.ContextCompactionPolicy{
			TriggerRatio: .75, TargetRatio: .5, SummaryMaxTokens: 40, SummaryMaxBytes: 256,
			MaxCompactionsPerRun: 1, SourceTool: "source", SourcePageBytes: 32,
		},
	}}
	if point == "changed-policy" {
		rc.ContextPolicies["chat"].Compaction.SourcePageBytes++
	}
	cfg.LocalRunners["main"] = rc
	mesh, err := NewMesh(cfg)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(mesh, "main")
	if err != nil {
		t.Fatal(err)
	}
	if point == "steer" {
		model.onSummary = func(id contract.RunID) error { return client.Run(id).Steer(ctx, "more detail") }
	}
	return openTestSession(t, ctx, client, root, "compact")
}

func runCompactionTurns(t *testing.T, ctx context.Context, root, point string) {
	s := compactSession(t, ctx, root, point)
	for i, input := range []string{"keep this constraint", "continue"} {
		req := sessionRequest(s, input)
		req.Tools = []contract.ToolRef{"tool", "source"}
		run := startSessionRun(t, ctx, s, req)
		waitSessionRun(t, ctx, run, contract.Succeeded)
		commitSessionRun(t, ctx, s, req.ID, uint64(i+1))
	}
}

func TestSteerDuringCompaction(t *testing.T) {
	requireLocalRecovery(t)
	ctx, root := sessionTestContext(t), t.TempDir()
	runCompactionTurns(t, ctx, root, "steer")
	models := readRecoveryLog[contract.ModelRequest](t, root, "models")
	if len(models) != 5 || models[2].Step != 2 || len(models[2].Context.Summary) != 1 {
		t.Fatalf("unexpected model requests: %+v", models)
	}
	messages := models[2].Messages
	if len(messages) != 3 || messages[2].User == nil || messages[2].User.Text != "more detail" {
		t.Fatal("main request missed the follow-up accepted during compaction")
	}
	history := assertSessionVersion(t, ctx, compactSession(t, ctx, root, ""), 2, 9)
	if history.Messages[3].User == nil || history.Messages[3].User.Text != "more detail" {
		t.Fatal("committed history lost the follow-up")
	}
}

func TestSessionCompactionRecovery(t *testing.T) {
	requireLocalRecovery(t)
	for _, tc := range []struct {
		point           string
		outcome         contract.RunOutcome
		stop            contract.StopCode
		models, effects int
	}{
		{"summary-in-flight", contract.Failed, contract.StopModelInterrupted, 2, 0},
		{"missing-receipt", contract.ToolOutcomeUnknown, contract.StopToolUnknown, 3, 1},
		{"batch-committed", contract.Succeeded, "", 5, 1},
	} {
		t.Run(tc.point, func(t *testing.T) {
			root := t.TempDir()
			runSessionChild(t, root, "compact-"+tc.point, tc.point)
			ctx := sessionTestContext(t)
			s := compactSession(t, ctx, root, "")
			id, err := s.PendingRun(ctx)
			if err != nil || id == "" {
				t.Fatalf("pending run %q: %v", id, err)
			}
			if _, err := compactSession(t, ctx, root, "changed-policy").Recover(ctx, id); !errors.Is(err, contract.ErrRecoveryBinding) {
				t.Fatalf("changed policy: %v", err)
			}
			run, err := s.Recover(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			result := waitSessionRun(t, ctx, run, tc.outcome)
			if tc.stop != "" && (result.Stop == nil || result.Stop.Code != tc.stop) {
				t.Fatalf("stop: %+v", result.Stop)
			}
			models := readRecoveryLog[contract.ModelRequest](t, root, "models")
			effects := readRecoveryLog[contract.CallID](t, root, "effects")
			if len(models) != tc.models || len(effects) != tc.effects {
				t.Fatalf("dispatches: %d models, %v effects", len(models), effects)
			}
			if tc.outcome != contract.Succeeded {
				return
			}
			if len(result.ContextCompactions) != 1 || result.ContextCompactions[0].Selection != "summary" ||
				result.Usage == nil || *result.Usage != (contract.Usage{InputTokens: 17, OutputTokens: 7}) {
				t.Fatalf("lost summary accounting: %+v", result)
			}
			before, after := models[2], models[3]
			if len(before.Context.Summary) != 1 || !reflect.DeepEqual(before.Context.Summary, after.Context.Summary) ||
				len(after.Messages) != 4 || after.Messages[0].User.Text != "keep this constraint" || after.Messages[1].User.Text != "continue" ||
				after.Messages[3].Tool.Result.Completion.Content != "original result" || after.MaxOutputBytes >= before.MaxOutputBytes {
				t.Fatalf("wrong recovered model input: %+v", after)
			}
			var page contract.ContextSourcePage
			if len(result.Messages) != 6 || json.Unmarshal([]byte(result.Messages[4].Tool.Result.Completion.Content), &page) != nil ||
				string(page.Content) != "prior evidence" || !page.EOF {
				t.Fatalf("source tool did not recover the original: %+v", result)
			}
			// A fresh host must recover the same published reference from a retained terminal.
			reopened := compactSession(t, ctx, root, "")
			retained, err := reopened.Recover(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			page, err = retained.ReadSource(ctx, before.Context.Summary[0].Sources[0], 6, 10)
			if err != nil || string(page.Content) != "evidence" || !page.EOF {
				t.Fatalf("retained source: %+v, %v", page, err)
			}
			commitSessionRun(t, ctx, reopened, id, 2)
			history := assertSessionVersion(t, ctx, reopened, 2, 8)
			if history.Messages[1].Assistant.Text != "prior evidence" || history.Messages[4].Tool.Result.Completion.Content != "original result" {
				t.Fatal("compacted view replaced original session history")
			}
		})
	}
}
