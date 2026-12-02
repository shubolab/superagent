package superagent_test

import (
	"context"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shubolab/superagent"
)

// Exercise the host-facing composition: one logical Run, several charged
// attempts, an independent Observe stream, and hooks reentering Wait/Cancel.
func TestRuntimePoliciesCompose(t *testing.T) {
	for _, tc := range []struct {
		name    string
		budget  uint64
		calls   uint64
		outcome superagent.RunOutcome
		stop    superagent.StopCode
	}{
		{"retry-success", 2, 2, superagent.Succeeded, ""},
		{"budget-stop", 1, 1, superagent.BudgetExceeded, superagent.StopModelRequestLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := hostContext(t, "alice")
			var attempts atomic.Uint64
			model := modelFunc(func(_ context.Context, req superagent.ModelRequest) (superagent.ModelStream, error) {
				if req.RunID != "policy" || req.Step != 1 {
					return nil, superagent.ErrModelResponseProtocol
				}
				if attempts.Add(1) == 1 {
					return nil, superagent.ErrModelRateLimited
				}
				return scripted(delta("ready"), superagent.ModelEvent{
					Kind: superagent.ModelCompleted,
					Reply: &superagent.ModelReply{Finish: superagent.ModelFinishStop, Text: "ready",
						Usage: &superagent.Usage{InputTokens: 3, OutputTokens: 1}},
				}), nil
			})
			type notification struct {
				metadata superagent.RunMetadata
				result   superagent.Result
				err      error
			}
			notifications := make(chan notification, 4)
			var client *superagent.Client
			cfg := hostConfig(model)
			rc := cfg.LocalRunners["main"]
			rc.DefaultBudget.MaxModelRequests = pointer(tc.budget)
			rc.BudgetCaps = rc.DefaultBudget
			rc.ModelRetry = &superagent.ModelRetryPolicy{
				MaxAttempts: 3, InitialBackoff: time.Millisecond, MaxBackoff: time.Millisecond,
			}
			rc.RunHook = func(metadata superagent.RunMetadata) {
				handle := client.Run(metadata.RunID)
				result, err := handle.Wait(ctx)
				if err == nil {
					err = handle.Cancel(ctx)
				}
				notifications <- notification{metadata, result, err}
			}
			cfg.LocalRunners["main"] = rc
			client = newClient(t, cfg)
			run := start(t, ctx, client, request("policy"))
			result := wait(t, ctx, run, tc.outcome)
			events := readToEOF(t, observe(t, ctx, run))
			if attempts.Load() != tc.calls || events[0].Kind != superagent.EventRunStarted ||
				events[len(events)-1].Kind != superagent.EventRunFinished {
				t.Fatalf("attempts=%d events=%+v", attempts.Load(), events)
			}
			started, finished := 0, 0
			for _, event := range events {
				switch event.Kind {
				case superagent.EventRunStarted:
					started++
				case superagent.EventRunFinished:
					finished++
				}
			}
			if started != 1 || finished != 1 {
				t.Fatalf("retry changed logical lifecycle: %+v", events)
			}
			for _, phase := range []superagent.RunPhase{superagent.RunActivated, superagent.RunFinished} {
				n := recv(t, ctx, notifications)
				m := n.metadata
				if n.err != nil || !reflect.DeepEqual(n.result, result) || m.Phase != phase ||
					m.Origin != superagent.RunFresh || m.Runner != "main" || m.Subject != "alice" ||
					m.Model != "chat" || m.RunID != run.ID() || m.Failure != "" || m.Dropped != 0 {
					t.Fatalf("hook metadata/result: %+v, error=%v", n, n.err)
				}
				if phase == superagent.RunFinished && (m.Outcome != tc.outcome || m.Stop != tc.stop ||
					m.Elapsed < 0 || !reflect.DeepEqual(m.Usage, result.Usage)) {
					t.Fatalf("terminal hook disagrees with authoritative result: %+v / %+v", m, result)
				}
			}
		})
	}
}
