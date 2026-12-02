package superagent_test

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shubolab/superagent"
)

// Match the public input-byte contract, including optional tools and summaries.
func retryInputBytes(req superagent.ModelRequest) uint64 {
	var summary []superagent.ContextSummaryEntry
	if req.Context != nil {
		summary = req.Context.Summary
	}
	data, _ := json.Marshal(struct {
		Instruction string
		Messages    []superagent.Message
		Tools       []superagent.ModelTool           `json:",omitempty"`
		Summary     []superagent.ContextSummaryEntry `json:",omitempty"`
	}{req.Instruction, req.Messages, req.Tools, summary})
	return uint64(len(data))
}

func TestModelRetryCompactionAndMainRequests(t *testing.T) {
	for _, mode := range []string{"success", "exhausted fallback", "request budget", "nonretry error", "stream error", "default single"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := hostContext(t, "alice")
				var summaries, main int
				var summaryBytes uint64
				model := &compactFixture{modelFunc: func(_ context.Context, req superagent.ModelRequest) (superagent.ModelStream, error) {
					if isSummary(req) {
						summaries++
						summaryBytes += retryInputBytes(req)
						if req.Step != 1 || len(req.Tools) != 0 {
							t.Errorf("summary attempt changed identity: %+v", req)
						}
						switch mode {
						case "nonretry error":
							return nil, superagent.ErrModelAuthFailed
						case "stream error":
							return &retrySummaryErrorStream{}, nil
						case "exhausted fallback", "request budget", "default single":
							return nil, superagent.ErrModelRateLimited
						}
						if summaries == 1 {
							return nil, superagent.ErrModelRateLimited
						}
						sources, err := summarySources(req)
						if err != nil || len(sources) == 0 {
							t.Errorf("summary sources: %v", err)
							return nil, superagent.ErrInvalidRequest
						}
						return scripted(summaryReply(sources[0].Ref)), nil
					}
					main++
					if req.Step != 2 || (len(req.Context.Summary) > 0) != (mode == "success") {
						t.Errorf("main attempt changed identity or view: %+v", req)
					}
					if mode == "success" && main == 1 {
						return nil, superagent.ErrModelOverloaded
					}
					return scripted(completed("done")), nil
				}}
				cfg := compactConfig(model)
				rc := cfg.LocalRunners["main"]
				rc.ModelRetry = &superagent.ModelRetryPolicy{MaxAttempts: 2, InitialBackoff: time.Second, MaxBackoff: time.Second}
				p := rc.ContextPolicies["chat"]
				p.Compaction.TriggerRatio, p.Compaction.TargetRatio = .55, .40
				if mode == "default single" {
					rc.ModelRetry = nil
				}
				cfg.LocalRunners["main"] = rc
				req := compactRequest()
				req.History = append(req.History[:2], req.History[3:]...)
				want, wantSummaries, wantMain := superagent.Succeeded, 2, 1
				if mode == "success" {
					wantMain = 2
					req.Budget.MaxModelRequests = pointer(uint64(4))
				} else if mode == "request budget" {
					req.Budget.MaxModelRequests = pointer(uint64(2))
					want, wantMain = superagent.BudgetExceeded, 0
				} else if mode == "exhausted fallback" {
					req.Budget.MaxModelRequests = pointer(uint64(3))
				} else {
					wantSummaries = 1
				}
				run := start(t, ctx, newClient(t, cfg), req)
				result := wait(t, ctx, run, want)
				if summaries != wantSummaries || main != wantMain || len(result.ContextCompactions) != 1 ||
					result.ContextCompactions[0].SummaryInputBytes != summaryBytes {
					t.Fatalf("summary=%d main=%d bytes=%d diagnostics=%+v", summaries, main, summaryBytes, result.ContextCompactions)
				}
				if mode == "request budget" && (result.Stop == nil || result.Stop.Code != superagent.StopModelRequestLimit) {
					t.Fatalf("budget stop=%+v", result.Stop)
				}
			})
		})
	}
}

type retrySummaryErrorStream struct{}

func (*retrySummaryErrorStream) Recv() (superagent.ModelEvent, error) {
	return superagent.ModelEvent{}, superagent.ErrModelRateLimited
}
func (*retrySummaryErrorStream) Close() error { return nil }

func TestModelRetryCompactionCancellationAndDeadline(t *testing.T) {
	for _, stop := range []string{"cancel", "deadline"} {
		t.Run(stop, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := hostContext(t, "alice")
				called := make(chan struct{})
				calls := 0
				m := &compactFixture{modelFunc: func(_ context.Context, req superagent.ModelRequest) (superagent.ModelStream, error) {
					calls++
					if !isSummary(req) {
						t.Error("main dispatched after summary cancellation")
					}
					close(called)
					return nil, superagent.ErrModelRateLimited
				}}
				cfg := compactConfig(m)
				rc := cfg.LocalRunners["main"]
				rc.ModelRetry = &superagent.ModelRetryPolicy{MaxAttempts: 3, InitialBackoff: time.Minute, MaxBackoff: time.Minute}
				cfg.LocalRunners["main"] = rc
				req := compactRequest()
				req.Budget.Timeout = pointer(time.Second)
				run := start(t, ctx, newClient(t, cfg), req)
				<-called
				synctest.Wait()
				want := superagent.TimedOut
				if stop == "cancel" {
					if err := run.Cancel(ctx); err != nil {
						t.Fatal(err)
					}
					want = superagent.Cancelled
				}
				result := wait(t, ctx, run, want)
				synctest.Wait()
				if calls != 1 || result.Answer != nil {
					t.Fatalf("calls=%d, result=%+v", calls, result)
				}
			})
		})
	}
}

var _ superagent.ModelStream = (*retrySummaryErrorStream)(nil)

func TestModelRetryProviderStreamAndError(t *testing.T) {
	ctx := hostContext(t, "alice")
	stream := scripted(completed("must not read"))
	calls := 0
	cfg := hostConfig(modelFunc(func(context.Context, superagent.ModelRequest) (superagent.ModelStream, error) {
		calls++
		return stream, superagent.ErrModelRateLimited
	}))
	rc := cfg.LocalRunners["main"]
	rc.DefaultBudget.MaxModelRequests = pointer(uint64(3))
	rc.BudgetCaps = rc.DefaultBudget
	rc.ModelRetry = &superagent.ModelRetryPolicy{MaxAttempts: 3, InitialBackoff: time.Second, MaxBackoff: time.Second}
	cfg.LocalRunners["main"] = rc
	result := wait(t, ctx, start(t, ctx, newClient(t, cfg), request("mixed")), superagent.Failed)
	if calls != 1 || stream.closeHits.Load() != 1 || len(stream.receiving) != 0 || result.Stop.Code != superagent.StopModelRateLimited {
		t.Fatalf("calls=%d closes=%d reads=%d result=%+v", calls, stream.closeHits.Load(), len(stream.receiving), result)
	}
}

func TestModelRetryDoesNotReplayCompletedTools(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := hostContext(t, "alice")
		attempts := make(map[uint32]int)
		cfg := compactConfig(modelFunc(func(_ context.Context, req superagent.ModelRequest) (superagent.ModelStream, error) {
			attempts[req.Step]++
			if attempts[req.Step] == 1 {
				return nil, superagent.ErrModelRateLimited
			}
			if req.Step == 1 {
				return scripted(dataCall("once")), nil
			}
			if req.Step != 2 || len(req.Messages) != 3 || req.Messages[2].Tool == nil || req.Messages[2].Tool.Result.CallID != "once" {
				t.Errorf("retry lost the completed tool batch: %+v", req)
			}
			return scripted(completed("done")), nil
		}))
		rc := cfg.LocalRunners["main"]
		rc.ContextPolicies = nil
		rc.ModelRetry = &superagent.ModelRetryPolicy{MaxAttempts: 2, InitialBackoff: time.Second, MaxBackoff: time.Second}
		cfg.LocalRunners["main"] = rc
		hits := 0
		binding := cfg.LocalTools["data"]
		binding.Tool = compactTool(func(_ context.Context, req superagent.ToolRequest) (superagent.ToolResult, error) {
			hits++
			return dataReceipt(req.RunID, req.CallID, "effect confirmed"), nil
		})
		cfg.LocalTools["data"] = binding
		req := request("tools")
		req.Tools = []superagent.ToolRef{"data"}
		req.Budget.MaxModelRequests = pointer(uint64(4))
		result := wait(t, ctx, start(t, ctx, newClient(t, cfg), req), superagent.Succeeded)
		if hits != 1 || attempts[1] != 2 || attempts[2] != 2 || len(result.Messages) != 4 {
			t.Fatalf("tool hits=%d model attempts=%v result=%+v", hits, attempts, result)
		}
	})
}
