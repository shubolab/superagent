package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	agent "github.com/shubolab/superagent"
)

const runTimeout = 5 * time.Second

type control struct {
	mu            sync.Mutex
	mode          int // 0 succeeds, 1 cancels an established stream, 2 exhausts requests.
	first, second uint64
	tools         uint64
	ready         chan struct{}
}

type workload struct {
	mu       sync.Mutex
	runs     map[agent.RunID]*control // Only this round's runs; removed after settlement.
	complete atomic.Uint64
	success  atomic.Uint64
	cancel   atomic.Uint64
	budget   atomic.Uint64
	attempts atomic.Uint64
	tools    atomic.Uint64
	opened   atomic.Int64
	closed   atomic.Int64
	active   atomic.Int64
	peak     atomic.Int64
	hooks    atomic.Uint64
	dropped  atomic.Uint64
}

func (w *workload) snapshot() counts {
	return counts{Completed: w.complete.Load(), Succeeded: w.success.Load(), Cancelled: w.cancel.Load(),
		BudgetStopped: w.budget.Load(), Attempts: w.attempts.Load(), Tools: w.tools.Load(),
		Opened: w.opened.Load(), Closed: w.closed.Load(), Active: w.active.Load(), Peak: w.peak.Load(),
		HookFinished: w.hooks.Load(), HookDropped: w.dropped.Load()}
}

func (w *workload) lookup(id agent.RunID) *control {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.runs[id]
}

func (w *workload) Generate(ctx context.Context, req agent.ModelRequest) (agent.ModelStream, error) {
	c := w.lookup(req.RunID)
	if c == nil {
		return nil, errors.New("unexpected model dispatch")
	}
	w.attempts.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	var reply agent.ModelReply
	switch req.Step {
	case 1:
		c.first++
		if c.first == 1 {
			return nil, agent.ErrModelRateLimited
		}
		reply = agent.ModelReply{Finish: agent.ModelFinishToolCalls,
			ToolCalls: []agent.ModelToolCall{{CallID: "once", Tool: "fixture", Arguments: json.RawMessage(`{}`)}}}
	case 2:
		c.second++
		if c.second == 1 {
			return nil, agent.ErrModelOverloaded
		}
		last := req.Messages[len(req.Messages)-1].Tool
		if last == nil || last.Result.RunID != req.RunID || last.Result.CallID != "once" ||
			last.Result.State != agent.ToolExecutionKnown || c.tools != 1 {
			return nil, errors.New("tool result missing or repeated")
		}
		reply = agent.ModelReply{Finish: agent.ModelFinishStop, Text: strings.Repeat("x", 1024)}
	default:
		return nil, errors.New("unexpected model step")
	}
	n := w.active.Add(1)
	for old := w.peak.Load(); n > old && !w.peak.CompareAndSwap(old, n); old = w.peak.Load() {
	}
	w.opened.Add(1)
	s := &fixtureStream{ctx: ctx, done: make(chan struct{}), w: w}
	if req.Step == 2 {
		s.events = append(s.events, agent.ModelEvent{Kind: agent.ModelTextDelta, TextDelta: reply.Text})
		if c.mode == 1 {
			s.ready = c.ready
			return s, nil
		}
	}
	s.events = append(s.events, agent.ModelEvent{Kind: agent.ModelCompleted, Reply: &reply})
	return s, nil
}

type fixtureStream struct {
	ctx    context.Context
	done   chan struct{}
	once   sync.Once
	events []agent.ModelEvent // Recv has one caller; Close only closes done.
	ready  chan struct{}
	w      *workload
}

func (s *fixtureStream) Recv() (agent.ModelEvent, error) {
	select {
	case <-s.done:
		return agent.ModelEvent{}, agent.ErrStreamClosed
	case <-s.ctx.Done():
		return agent.ModelEvent{}, s.ctx.Err()
	default:
	}
	if len(s.events) != 0 {
		event := s.events[0]
		s.events = s.events[1:]
		return event, nil
	}
	if s.ready != nil {
		close(s.ready) // Reached the second Recv: the oversized delta was published.
		s.ready = nil
		select {
		case <-s.ctx.Done():
			return agent.ModelEvent{}, s.ctx.Err()
		case <-s.done:
			return agent.ModelEvent{}, agent.ErrStreamClosed
		}
	}
	return agent.ModelEvent{}, io.EOF
}

func (s *fixtureStream) Close() error {
	s.once.Do(func() {
		close(s.done)
		s.w.closed.Add(1)
		s.w.active.Add(-1)
	})
	return nil
}

type fixtureTool struct{ w *workload }

func (f fixtureTool) Invoke(ctx context.Context, req agent.ToolRequest) (agent.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return agent.ToolResult{}, err
	}
	c := f.w.lookup(req.RunID)
	if c == nil {
		return agent.ToolResult{}, errors.New("unexpected tool dispatch")
	}
	c.mu.Lock()
	c.tools++
	c.mu.Unlock()
	f.w.tools.Add(1)
	return agent.ToolResult{RunID: req.RunID, CallID: req.CallID, State: agent.ToolExecutionKnown,
		Completion: &agent.ToolCompletion{Outcome: agent.ToolSucceeded, Content: "confirmed"}}, nil
}

// This pure tool has no external effects. The workload never restarts an
// in-flight Run; an absent receipt would leave its outcome unknown on recovery.
func (fixtureTool) QueryReceipt(context.Context, agent.ReceiptKey) (*agent.ToolReceipt, error) {
	return nil, nil
}

func ptr[T any](v T) *T { return &v }

func newClient(root string, retention time.Duration, w *workload) (*agent.Client, error) {
	budget := agent.Budget{Timeout: ptr(runTimeout), MaxModelRequests: ptr(uint64(4)),
		MaxModelInputBytes: ptr(uint64(128 << 10)), MaxOutputBytes: ptr(uint64(4096)),
		MaxToolRequests: ptr(uint64(1)), MaxToolScanBytes: ptr(uint64(0))}
	cfg := agent.MeshConfig{
		LocalModels: map[agent.ModelRef]agent.ModelProvider{"offline": w},
		LocalTools: map[agent.ToolRef]agent.LocalToolBinding{"fixture": {
			Spec: agent.ToolSpec{Description: "pure offline fixture", InputSchema: json.RawMessage(`{"type":"object"}`),
				Limits: agent.ToolLimits{MaxResultBytes: 1024}}, Tool: fixtureTool{w},
		}},
		LocalRunners: map[agent.RunnerRef]agent.RunnerConfig{"local": {
			AllowedModels: map[agent.SubjectID][]agent.ModelRef{"local": {"offline"}},
			AllowedTools:  map[agent.SubjectID]map[agent.ToolRef]agent.ToolPermission{"local": {"fixture": {}}},
			DefaultBudget: budget, BudgetCaps: budget, ObserveBufferBytes: 512, ResultRetention: retention,
			Recovery:      &agent.RecoveryConfig{Directory: filepath.Join(root, "runs"), BindingVersion: "soak-v1", ReconcileTimeout: time.Second},
			ModelRetry:    &agent.ModelRetryPolicy{MaxAttempts: 2, InitialBackoff: time.Millisecond, MaxBackoff: time.Millisecond},
			RunHookBuffer: 64, RunHook: func(m agent.RunMetadata) {
				w.dropped.Add(m.Dropped)
				if m.Phase == agent.RunFinished {
					w.hooks.Add(1)
				}
			},
		}},
		ResolveCaller: func(context.Context) (agent.SubjectID, error) { return "local", nil },
	}
	mesh, err := agent.NewMesh(cfg)
	if err != nil {
		return nil, err
	}
	return agent.NewClient(mesh, "local")
}

func (w *workload) turn(ctx context.Context, client *agent.Client, session *agent.Session, round, slot int) (id agent.RunID, err error) {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	id = session.NewRunID()
	c := &control{mode: (round + slot) % 3, ready: make(chan struct{})}
	w.mu.Lock()
	w.runs[id] = c
	w.mu.Unlock()
	defer func() { w.mu.Lock(); delete(w.runs, id); w.mu.Unlock() }()
	run := client.Run(id)
	settled := false
	defer func() {
		if !settled {
			cleanup, stop := context.WithTimeout(context.Background(), runTimeout)
			defer stop()
			cancelErr := run.Cancel(cleanup)
			_, waitErr := run.Wait(cleanup)
			if !errors.Is(cancelErr, agent.ErrRunNotFound) {
				err = errors.Join(err, cancelErr, waitErr)
			}
		}
	}()
	req := agent.StartRequest{ID: id, Model: "offline", Input: agent.UserMessage{Text: "offline fixture"}, Tools: []agent.ToolRef{"fixture"}}
	if c.mode == 2 {
		req.Budget.MaxModelRequests = ptr(uint64(3))
	}
	run, err = session.Start(ctx, req)
	if err != nil {
		// Start can fail before producing a handle; retain the original ID for cleanup.
		run = client.Run(id)
		return id, fmt.Errorf("start: %w", err)
	}
	observer, err := run.Observe(ctx)
	if err != nil {
		return id, fmt.Errorf("observe: %w", err)
	}
	defer observer.Close()
	if (round+slot)%2 == 0 {
		if err := observer.Close(); err != nil {
			return id, err
		}
	}
	if c.mode == 1 {
		select {
		case <-c.ready:
		case <-ctx.Done():
			return id, fmt.Errorf("cancel barrier: %w", ctx.Err())
		}
		if err := run.Cancel(ctx); err != nil {
			return id, err
		}
	}
	result, err := run.Wait(ctx)
	if err != nil {
		return id, fmt.Errorf("wait: %w", err)
	}
	settled = true
	want := []agent.RunOutcome{agent.Succeeded, agent.Cancelled, agent.BudgetExceeded}[c.mode]
	if result.RunID != id || result.Outcome != want ||
		(result.Cleanup != "" && result.Cleanup != agent.CleanupReleased) ||
		(c.mode == 2 && (result.Stop == nil || result.Stop.Code != agent.StopModelRequestLimit)) {
		return id, fmt.Errorf("unexpected terminal identity, outcome or cleanup: outcome=%s stop=%v cleanup=%s", result.Outcome, result.Stop, result.Cleanup)
	}
	c.mu.Lock()
	valid := c.first == 2 && c.second == uint64(2-c.mode/2) && c.tools == 1
	c.mu.Unlock()
	if !valid {
		return id, errors.New("retry accounting or single tool invocation violated")
	}
	receipt, err := session.CommitRun(ctx, id)
	if err != nil {
		return id, fmt.Errorf("commit: %w", err)
	}
	again, err := session.CommitRun(ctx, id)
	if err != nil || receipt != again || receipt.RunID != id || receipt.Version != uint64(round+1) {
		return id, errors.New("commit identity or idempotency violated")
	}
	turn, err := session.ReadTurn(ctx, receipt.Version)
	if err != nil || turn.Commit != receipt || turn.Outcome != want {
		return id, errors.New("committed turn changed")
	}
	if pending, err := session.PendingRun(ctx); err != nil || pending != "" {
		return id, errors.New("pending run remained after commit")
	}
	w.complete.Add(1)
	switch c.mode {
	case 0:
		w.success.Add(1)
	case 1:
		w.cancel.Add(1)
	case 2:
		w.budget.Add(1)
	}
	return id, nil
}

func pause(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func execute(ctx context.Context, o options) (r report, err error) {
	r = initialReport(o)
	started := time.Now()
	root, err := os.MkdirTemp("", "superagent-soak-state-")
	if err != nil {
		return r, err
	}
	defer func() {
		removeErr := os.RemoveAll(root)
		r.StateRemoved = removeErr == nil
		r.Elapsed = time.Since(started)
		err = errors.Join(err, removeErr)
		if err != nil {
			r.Stop = "failed"
			if errors.Is(err, context.Canceled) {
				r.Stop = "cancelled"
			} else if errors.Is(err, context.DeadlineExceeded) {
				r.Stop = "deadline"
			}
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	w := &workload{runs: make(map[agent.RunID]*control)}
	client, err := newClient(root, r.Retention, w)
	if err != nil {
		return r, err
	}
	defer func() { runtime.KeepAlive(client); runtime.KeepAlive(w) }()
	sessions := make([]*agent.Session, o.Sessions)
	last := make([]agent.RunID, o.Sessions)
	for i := range sessions {
		sessions[i], err = client.OpenSession(ctx, agent.SessionID(fmt.Sprintf("session-%d", i)), agent.SessionConfig{
			Directory: filepath.Join(root, "sessions"), MaxTurns: uint64(o.Rounds), MaxHistoryBytes: 4096,
		})
		if err != nil {
			return r, err
		}
	}
	collect := func(phase string) error {
		if len(r.Samples) >= 253 && phase == "workload" {
			r.SamplesOmitted++
			return nil
		}
		s, err := takeSample(root, phase, started, w)
		if err == nil {
			r.Samples = append(r.Samples, s)
		}
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, collect("failed"))
		}
	}()
	if err := collect("assembled"); err != nil {
		return r, err
	}
	if o.profile {
		if err := writeProfile(o.output, "heap-before.pprof", "heap"); err != nil {
			return r, err
		}
	}
	workStarted, sampled := time.Now(), time.Now()
	for round := 0; round < o.Rounds; round++ {
		if o.Duration > 0 && time.Since(workStarted) >= o.Duration {
			r.Stop = "duration"
			break
		}
		if err := ctx.Err(); err != nil {
			return r, err
		}
		results := make(chan error, o.Sessions)
		for i, session := range sessions {
			go func() {
				id, err := w.turn(ctx, client, session, round, i)
				last[i] = id
				results <- err
			}()
		}
		for range sessions {
			err = errors.Join(err, <-results)
		}
		if err != nil {
			return r, err
		}
		r.Rounds++
		if time.Since(sampled) >= o.Sample {
			if err := collect("workload"); err != nil {
				return r, err
			}
			sampled = time.Now()
		}
		if round+1 < o.Rounds {
			delay := o.Interval
			if o.Duration > 0 {
				delay = min(delay, max(o.Duration-time.Since(workStarted), 0))
			}
			if err := pause(ctx, delay); err != nil {
				return r, err
			}
		}
	}
	if r.Stop == "" {
		r.Stop = "round_limit"
	}
	// Telemetry is best effort. Give the prompt host callback a bounded drain
	// opportunity; delivery counts remain observations, never a billing ledger.
	for until := time.Now().Add(time.Second); w.hooks.Load() < w.complete.Load() && time.Now().Before(until); {
		if err := pause(ctx, time.Millisecond); err != nil {
			return r, err
		}
	}
	c := w.snapshot()
	if c.Active != 0 || c.Closed != c.Opened || c.Tools != c.Completed ||
		c.Attempts != 4*c.Completed-c.BudgetStopped || c.Opened != int64(2*c.Completed-c.BudgetStopped) {
		return r, errors.New("terminal stream or attempt accounting violated")
	}
	if err := collect("workload_final"); err != nil {
		return r, err
	}
	if err := pause(ctx, r.Retention+20*time.Millisecond); err != nil {
		return r, err
	}
	// A duplicate direct Start conflicts with the durable session checkpoint,
	// while Start sweeps expired in-memory runs. It must not invoke the model.
	if len(last) != 0 && last[0] != "" {
		probe, err := client.Start(ctx, agent.StartRequest{ID: last[0], Model: "offline", Input: agent.UserMessage{Text: "offline fixture"}})
		if probe != nil || !errors.Is(err, agent.ErrStartConflict) || w.attempts.Load() != c.Attempts {
			return r, errors.New("retention sweep dispatched work or lost durable conflict")
		}
	}
	if err := collect("after_retention_start_sweep"); err != nil {
		return r, err
	}
	if o.profile {
		if err := writeProfile(o.output, "heap-after.pprof", "heap"); err != nil {
			return r, err
		}
		if err := writeProfile(o.output, "allocs.pprof", "allocs"); err != nil {
			return r, err
		}
	}
	return r, nil
}
