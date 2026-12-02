package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shubolab/superagent/internal/contract"
	"github.com/shubolab/superagent/internal/durable"
)

func hookRunner(t *testing.T, hook contract.RunHook, open OpenModel, configure ...func(*contract.RunnerConfig)) *Runner {
	t.Helper()
	budget := contract.Budget{Timeout: ptr(3 * time.Second), MaxModelRequests: ptr(uint64(1)),
		MaxModelInputBytes: ptr(uint64(4096)), MaxOutputBytes: ptr(uint64(1024))}
	cfg := contract.RunnerConfig{RunHook: hook, RunHookBuffer: 128,
		AllowedModels: map[contract.SubjectID][]contract.ModelRef{"owner": {"model"}},
		DefaultBudget: budget, BudgetCaps: budget, ObserveBufferBytes: 4096, ResultRetention: time.Minute}
	for _, fn := range configure {
		fn(&cfg)
	}
	if open == nil {
		open = func(context.Context, contract.SubjectID, contract.ModelRequest) (contract.ModelStream, error) {
			return &hookStream{}, nil
		}
	}
	r, err := New(cfg, map[contract.ModelRef]struct{}{"model": {}}, open)
	if err != nil {
		t.Fatal(err)
	}
	r.ref = "runner"
	return r
}

type hookStream struct{ sent bool }

func (s *hookStream) Recv() (contract.ModelEvent, error) {
	if s.sent {
		return contract.ModelEvent{}, io.EOF
	}
	s.sent = true
	return contract.ModelEvent{Kind: contract.ModelCompleted, Reply: &contract.ModelReply{
		Finish: contract.ModelFinishStop, Text: "private-answer", Usage: &contract.Usage{InputTokens: 7, OutputTokens: 2},
	}}, nil
}
func (*hookStream) Close() error { return nil }

func hookRequest(id contract.RunID) contract.StartRequest {
	return contract.StartRequest{ID: id, Model: "model", Instruction: "private-instruction",
		Input: contract.UserMessage{Text: "private-input"}}
}

func receiveHook(t *testing.T, events <-chan contract.RunMetadata) contract.RunMetadata {
	t.Helper()
	select {
	case event := <-events:
		return event
	case <-time.After(3 * time.Second):
		t.Fatal("hook delivery timed out")
		return contract.RunMetadata{}
	}
}

func waitHookIdle(t *testing.T, d *runHookDispatcher) {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		d.mu.Lock()
		idle := !d.active && d.size == 0
		d.mu.Unlock()
		if idle {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("hook worker did not exit when idle")
		case <-tick.C:
		}
	}
}

func TestRunHookCompletionAndIndependentObserve(t *testing.T) {
	for _, observation := range []string{"none", "closed", "cancelled", "overflow"} {
		t.Run(observation, func(t *testing.T) {
			events := make(chan contract.RunMetadata, 8)
			r := hookRunner(t, func(m contract.RunMetadata) { events <- m }, nil, func(cfg *contract.RunnerConfig) {
				if observation == "overflow" {
					cfg.ObserveBufferBytes = 1
				}
			})
			req := hookRequest("run")
			if _, err := r.Start(t.Context(), "owner", req); err != nil {
				t.Fatal(err)
			}
			if observation != "none" {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				stream, err := r.Observe(ctx, "owner", req.ID)
				if err != nil {
					t.Fatal(err)
				}
				defer stream.Close()
				switch observation {
				case "closed":
					_ = stream.Close()
				case "cancelled":
					cancel()
				case "overflow":
					if _, err := stream.Recv(); !errors.Is(err, contract.ErrObserveOverflow) {
						t.Fatalf("overflow: %v", err)
					}
				}
			}
			result, err := r.Wait(t.Context(), "owner", req.ID)
			if err != nil || result.Outcome != contract.Succeeded {
				t.Fatalf("result: %+v, %v", result, err)
			}
			first, last := receiveHook(t, events), receiveHook(t, events)
			if first.Phase != contract.RunActivated || first.Origin != contract.RunFresh || first.Elapsed != 0 || first.Outcome != "" {
				t.Fatalf("activation: %+v", first)
			}
			if last.Phase != contract.RunFinished || last.Origin != contract.RunFresh || last.Outcome != result.Outcome ||
				last.Failure != "" || last.Elapsed < 0 || last.At.Before(first.At) || last.Elapsed != last.At.Sub(first.At) ||
				last.RunID != req.ID || last.Runner != "runner" || last.Subject != "owner" || last.Model != req.Model ||
				last.Step != 1 || last.Usage == nil || *last.Usage != *result.Usage {
				t.Fatalf("terminal metadata: %+v", last)
			}
			encoded, _ := json.Marshal(last)
			if strings.Contains(string(encoded), "private-") {
				t.Fatalf("content leaked: %s", encoded)
			}
			if _, err := r.Start(t.Context(), "owner", req); err != nil {
				t.Fatal(err)
			}
			waitHookIdle(t, r.runHooks)
			if len(events) != 0 {
				t.Fatal("idempotent Start repeated lifecycle hooks")
			}
		})
	}
}

func TestRunHookFailureCancellationAndDeadline(t *testing.T) {
	for _, mode := range []string{"failure", "cancel", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			events := make(chan contract.RunMetadata, 2)
			opened := make(chan struct{})
			r := hookRunner(t, func(m contract.RunMetadata) { events <- m }, func(ctx context.Context, _ contract.SubjectID, _ contract.ModelRequest) (contract.ModelStream, error) {
				close(opened)
				if mode == "failure" {
					return nil, fmt.Errorf("private-credential: %w", contract.ErrModelAuthFailed)
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}, func(cfg *contract.RunnerConfig) {
				if mode == "deadline" {
					cfg.DefaultBudget.Timeout = ptr(30 * time.Millisecond)
				}
			})
			if _, err := r.Start(t.Context(), "owner", hookRequest("run")); err != nil {
				t.Fatal(err)
			}
			select {
			case <-opened:
			case <-time.After(3 * time.Second):
				t.Fatal("model was not opened")
			}
			wantOutcome, wantStop := contract.Failed, contract.StopModelAuthFailed
			if mode == "cancel" {
				wantOutcome, wantStop = contract.Cancelled, contract.StopCancelled
				if err := r.Cancel(t.Context(), "owner", "run"); err != nil {
					t.Fatal(err)
				}
			} else if mode == "deadline" {
				wantOutcome, wantStop = contract.TimedOut, contract.StopDeadline
			}
			result, err := r.Wait(t.Context(), "owner", "run")
			if err != nil || result.Outcome != wantOutcome {
				t.Fatalf("result: %+v, %v", result, err)
			}
			_ = receiveHook(t, events)
			last := receiveHook(t, events)
			if last.Outcome != wantOutcome || last.Stop != wantStop || last.Failure != "" {
				t.Fatalf("terminal: %+v", last)
			}
			encoded, _ := json.Marshal(last)
			if strings.Contains(string(encoded), "private-") {
				t.Fatalf("raw error leaked: %s", encoded)
			}
		})
	}
}

func TestRunHookReentryAndPanic(t *testing.T) {
	for _, panicPhase := range []contract.RunPhase{"", contract.RunActivated, contract.RunFinished} {
		t.Run(string(panicPhase), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			checks := make(chan error, 2)
			var r *Runner
			r = hookRunner(t, func(m contract.RunMetadata) {
				// Waiting from activation cannot block model execution or terminal publication.
				result, err := r.Wait(ctx, m.Subject, m.RunID)
				if err == nil && result.Outcome != contract.Succeeded {
					err = fmt.Errorf("reentry result: %s", result.Outcome)
				}
				if err == nil && m.Phase == contract.RunFinished {
					err = r.Cancel(ctx, m.Subject, m.RunID)
					m.Usage.InputTokens = 999 // Metadata mutation cannot reach Result or checkpoint usage.
				}
				checks <- err
				if m.Phase == panicPhase {
					panic("private-hook-error")
				}
			}, nil)
			if _, err := r.Start(ctx, "owner", hookRequest("run")); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				select {
				case err := <-checks:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("hook reentry deadlocked")
				}
			}
			waitHookIdle(t, r.runHooks)
			result, err := r.Wait(ctx, "owner", "run")
			if err != nil || result.Usage.InputTokens != 7 {
				t.Fatalf("callback changed business result: %+v, %v", result, err)
			}
		})
	}
}

func TestRunHookConcurrentRuns(t *testing.T) {
	const count = 24
	var active atomic.Int32
	var overlapped atomic.Bool
	events := make(chan contract.RunMetadata, 2*count)
	r := hookRunner(t, func(m contract.RunMetadata) {
		if active.Add(1) != 1 {
			overlapped.Store(true)
		}
		events <- m
		active.Add(-1)
	}, nil)
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			id := contract.RunID(fmt.Sprint(i))
			if _, err := r.Start(t.Context(), "owner", hookRequest(id)); err != nil {
				t.Error(err)
				return
			}
			if _, err := r.Wait(t.Context(), "owner", id); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	phases := make(map[contract.RunID][]contract.RunPhase)
	for range 2 * count {
		m := receiveHook(t, events)
		if m.Dropped != 0 {
			t.Fatalf("unexpected loss: %+v", m)
		}
		phases[m.RunID] = append(phases[m.RunID], m.Phase)
	}
	for id, sequence := range phases {
		if len(sequence) != 2 || sequence[0] != contract.RunActivated || sequence[1] != contract.RunFinished {
			t.Fatalf("%s: %v", id, sequence)
		}
	}
	if len(phases) != count || overlapped.Load() {
		t.Fatalf("wrong Run count or concurrent callback on one Runner: %d/%v", len(phases), overlapped.Load())
	}
	waitHookIdle(t, r.runHooks)
}

func TestRunHookConcurrentRunners(t *testing.T) {
	entered, release := make(chan contract.RunMetadata, 2), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	hook := func(m contract.RunMetadata) {
		if m.Phase == contract.RunActivated {
			entered <- m
			<-release
		}
	}
	runners := []*Runner{hookRunner(t, hook, nil), hookRunner(t, hook, nil)}
	for i, r := range runners {
		r.ref = contract.RunnerRef(fmt.Sprint(i))
		if _, err := r.Start(t.Context(), "owner", hookRequest("run")); err != nil {
			t.Fatal(err)
		}
	}
	first, second := receiveHook(t, entered), receiveHook(t, entered)
	if first.Runner == second.Runner {
		t.Fatal("different runners did not dispatch concurrently")
	}
	unblock()
	for _, r := range runners {
		if _, err := r.Wait(t.Context(), "owner", "run"); err != nil {
			t.Fatal(err)
		}
		waitHookIdle(t, r.runHooks)
	}
}

func TestRunHookBlockedDeliveryIsBounded(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	events := make(chan contract.RunMetadata, 8)
	r := hookRunner(t, func(m contract.RunMetadata) {
		if m.RunID == "first" && m.Phase == contract.RunActivated {
			close(entered)
			<-release
		}
		events <- m
	}, nil, func(cfg *contract.RunnerConfig) { cfg.RunHookBuffer = 2 })
	// Hold the model until the first callback is in flight, making queue occupancy deterministic.
	r.open = func(ctx context.Context, _ contract.SubjectID, req contract.ModelRequest) (contract.ModelStream, error) {
		if req.RunID == "first" {
			select {
			case <-entered:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return &hookStream{}, nil
	}
	for i := range 100 {
		id := contract.RunID(fmt.Sprint(i))
		if i == 0 {
			id = "first"
		}
		if _, err := r.Start(t.Context(), "owner", hookRequest(id)); err != nil {
			t.Fatal(err)
		}
		if result, err := r.Wait(t.Context(), "owner", id); err != nil || result.Outcome != contract.Succeeded {
			t.Fatalf("blocked hook affected result: %+v, %v", result, err)
		}
	}
	d := r.runHooks
	d.mu.Lock()
	size, capacity, dropped := d.size, len(d.queue), d.dropped
	d.mu.Unlock()
	if size != 2 || capacity != 2 || dropped != 197 {
		t.Fatalf("unbounded or incorrect dispatcher: %d/%d, dropped=%d", size, capacity, dropped)
	}
	unblock()
	_ = receiveHook(t, events)
	if next := receiveHook(t, events); next.Dropped != dropped {
		t.Fatalf("loss count was not visible on next delivery: %+v", next)
	}
	_ = receiveHook(t, events)
	waitHookIdle(t, d)
	// An idle dispatcher restarts for subsequent work without retaining a worker.
	d.emit(contract.RunMetadata{RunID: "later"})
	if next := receiveHook(t, events); next.RunID != "later" || next.Dropped != 0 {
		t.Fatalf("restart: %+v", next)
	}
	waitHookIdle(t, d)
}

func TestRunHookRecoveryOrigins(t *testing.T) {
	if !durable.Supported {
		t.Skip("local recovery is unavailable")
	}
	for _, terminal := range []bool{false, true} {
		t.Run(fmt.Sprint(terminal), func(t *testing.T) {
			events := make(chan contract.RunMetadata, 4)
			var calls atomic.Uint32
			r := hookRunner(t, func(m contract.RunMetadata) { events <- m }, func(context.Context, contract.SubjectID, contract.ModelRequest) (contract.ModelStream, error) {
				calls.Add(1)
				return &hookStream{}, nil
			}, func(cfg *contract.RunnerConfig) {
				cfg.Recovery = &contract.RecoveryConfig{Directory: t.TempDir(), BindingVersion: "v1", ReconcileTimeout: time.Second}
			})
			req := hookRequest("run")
			req.Recoverable = true
			path, identity := r.recoveryPath("owner", req.ID)
			digest, err := durable.Digest(req)
			if err != nil {
				t.Fatal(err)
			}
			c := checkpoint{Format: 1, Identity: identity, BindingVersion: "v1", Request: req, RequestDigest: digest,
				Deadline: time.Now().Add(time.Second), ReconcileTimeout: time.Second, Budget: r.defaults, Balance: r.defaults,
				Step: 1, ModelInFlight: true, Messages: []contract.Message{{User: &req.Input}}, Usage: &contract.Usage{InputTokens: 4}}
			if terminal {
				c.Result = &contract.Result{RunID: req.ID, Outcome: contract.Succeeded, Usage: c.Usage, Cleanup: contract.CleanupReleased}
				c.FinishedAt = time.Now().Add(-time.Second)
			}
			if _, err := durable.Write(path, c); err != nil {
				t.Fatal(err)
			}
			if _, err := r.Recover(t.Context(), "owner", req.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := r.Wait(t.Context(), "owner", req.ID); err != nil {
				t.Fatal(err)
			}
			first := receiveHook(t, events)
			if terminal {
				if first.Origin != contract.RunRetainedTerminal || first.Phase != contract.RunRetained || first.Elapsed != 0 ||
					first.Outcome != contract.Succeeded || first.Cleanup != contract.CleanupReleased || first.Usage.InputTokens != 4 {
					t.Fatalf("terminal read created an execution: %+v", first)
				}
			} else {
				last := receiveHook(t, events)
				if first.Origin != contract.RunRecovered || first.Phase != contract.RunActivated || last.Origin != contract.RunRecovered ||
					last.Outcome != contract.Failed || last.Stop != contract.StopModelInterrupted || last.Usage.InputTokens != 4 {
					t.Fatalf("recovered interruption: %+v / %+v", first, last)
				}
			}
			if _, err := r.Recover(t.Context(), "owner", req.ID); err != nil {
				t.Fatal(err)
			}
			waitHookIdle(t, r.runHooks)
			if calls.Load() != 0 || len(events) != 0 {
				t.Fatalf("recovery read repeated execution/hooks: calls=%d, events=%d", calls.Load(), len(events))
			}
		})
	}
}

func TestRunHookFreshRecoverable(t *testing.T) {
	if !durable.Supported {
		t.Skip("local recovery is unavailable")
	}
	events := make(chan contract.RunMetadata, 2)
	r := hookRunner(t, func(m contract.RunMetadata) { events <- m }, nil, func(cfg *contract.RunnerConfig) {
		cfg.Recovery = &contract.RecoveryConfig{Directory: t.TempDir(), BindingVersion: "v1", ReconcileTimeout: time.Second}
	})
	req := hookRequest("run")
	req.Recoverable = true
	if _, err := r.Start(t.Context(), "owner", req); err != nil {
		t.Fatal(err)
	}
	first, last := receiveHook(t, events), receiveHook(t, events)
	path, identity := r.recoveryPath("owner", req.ID)
	record, err := readCheckpoint(path, identity)
	if err != nil || record.Result == nil || record.Result.Outcome != contract.Succeeded ||
		first.Origin != contract.RunFresh || last.Origin != contract.RunFresh || last.Outcome != record.Result.Outcome ||
		last.Usage == nil || *last.Usage != *record.Result.Usage || last.At.Before(record.FinishedAt) {
		t.Fatalf("notification preceded authoritative durable result: %+v / %+v, %v", last, record.Result, err)
	}
	if _, err := r.Start(t.Context(), "owner", req); err != nil {
		t.Fatal(err)
	}
	waitHookIdle(t, r.runHooks)
	if len(events) != 0 {
		t.Fatal("durable duplicate Start repeated hooks")
	}
}

func TestRunHookCleanupAndStorageFailure(t *testing.T) {
	for _, failure := range []string{"", "storage", "ownership"} {
		t.Run(failure, func(t *testing.T) {
			events := make(chan contract.RunMetadata, 2)
			r := hookRunner(t, func(m contract.RunMetadata) {
				events <- m
				if failure != "" {
					panic("private-hook-error")
				}
			}, nil)
			req := hookRequest("run")
			req.Tools = []contract.ToolRef{"tool"}
			s := newState(req, r.defaults, time.Now().Add(time.Second), 4096)
			defer s.cancel()
			r.mu.Lock()
			r.runs[runKey{subject: "owner", id: req.ID}] = s
			r.watchRun(s, "owner", contract.RunFresh)
			r.mu.Unlock()
			_ = receiveHook(t, events)
			s.mu.Lock()
			s.finishLocked(contract.Succeeded, &contract.AssistantMessage{Text: "private-answer"}, nil, nil)
			s.mu.Unlock()
			select {
			case <-events:
				t.Fatal("finished hook preceded cleanup/persistence")
			default:
			}
			s.mu.Lock()
			if failure == "storage" {
				// A real invalid storage path must keep its original PathError on Wait.
				path := filepath.Join(t.TempDir(), "missing", "private-path")
				s.checkpoint = &runCheckpoint{path: path}
			}
			if failure == "ownership" {
				s.failCheckpointLocked(contract.ErrRecoveryOwnershipLost)
			} else {
				s.publishFinishedLocked(contract.CleanupPending)
			}
			s.mu.Unlock()
			result, err := r.Wait(t.Context(), "owner", req.ID)
			last := receiveHook(t, events)
			if failure == "" {
				if err != nil || result.Cleanup != contract.CleanupPending || last.Cleanup != result.Cleanup || last.Outcome != contract.Succeeded {
					t.Fatalf("cleanup terminal: %+v / %+v, %v", result, last, err)
				}
			} else {
				want := contract.RunRecoveryStorageFailure
				if failure == "ownership" {
					want = contract.RunOwnershipLost
					if !errors.Is(err, contract.ErrRecoveryOwnershipLost) {
						t.Fatalf("ownership error lost: %v", err)
					}
				} else {
					var pathError *os.PathError
					if !errors.As(err, &pathError) || !strings.Contains(pathError.Path, "missing") {
						t.Fatalf("original storage error lost: %v", err)
					}
				}
				if !errors.Is(err, contract.ErrRecoveryStorage) || last.Failure != want || last.Outcome != "" || last.Stop != "" {
					t.Fatalf("unpersisted success escaped: %+v, %v", last, err)
				}
				encoded, _ := json.Marshal(last)
				if strings.Contains(string(encoded), "private-") || strings.Contains(string(encoded), "missing") {
					t.Fatalf("storage error text leaked: %s", encoded)
				}
			}
			waitHookIdle(t, r.runHooks)
		})
	}
}

func TestRunHookDisabledAndBufferValidation(t *testing.T) {
	r := hookRunner(t, nil, nil)
	if r.runHooks != nil {
		t.Fatal("disabled hooks allocated a dispatcher")
	}
	if _, err := r.Start(t.Context(), "owner", hookRequest("run")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Wait(t.Context(), "owner", "run"); err != nil {
		t.Fatal(err)
	}
	if s, _ := r.get("owner", "run"); s.lifecycle != nil {
		t.Fatal("disabled hooks installed lifecycle state")
	}
	if _, err := New(contract.RunnerConfig{RunHookBuffer: -1}, nil, nil); !errors.Is(err, contract.ErrInvalidConfiguration) {
		t.Fatalf("negative buffer: %v", err)
	}
	if d := newRunHookDispatcher(func(contract.RunMetadata) {}, 0); len(d.queue) != 64 {
		t.Fatalf("default capacity: %d", len(d.queue))
	}
}

func BenchmarkRunHookDispatch(b *testing.B) {
	for _, enabled := range []bool{false, true} {
		b.Run(fmt.Sprintf("enabled=%v", enabled), func(b *testing.B) {
			var hook contract.RunHook
			if enabled {
				hook = func(contract.RunMetadata) {}
			}
			r := &Runner{runHooks: newRunHookDispatcher(hook, 64)}
			s := &state{request: hookRequest("run"), result: contract.Result{Outcome: contract.Succeeded}, usage: &contract.Usage{InputTokens: 7}}
			b.ReportAllocs()
			for b.Loop() {
				r.watchRun(s, "owner", contract.RunFresh)
				s.completeRunHookLocked()
			}
		})
	}
}
