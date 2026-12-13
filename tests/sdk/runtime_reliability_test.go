//go:build darwin || linux

package superagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shubolab/superagent"
)

func reliabilityClient(tb testing.TB, root string, model superagent.ModelProvider, scheduling *superagent.SessionSchedulingConfig) *superagent.Client {
	tb.Helper()
	cfg := hostConfig(model)
	rc := cfg.LocalRunners["main"]
	rc.DefaultBudget.Timeout = pointer(15 * time.Second)
	rc.BudgetCaps.Timeout = pointer(15 * time.Second)
	rc.ObserveBufferBytes = 512
	rc.Recovery = &superagent.RecoveryConfig{Directory: filepath.Join(root, "runs"), BindingVersion: "reliability-v1", ReconcileTimeout: time.Second}
	rc.Scheduling = scheduling
	cfg.LocalRunners["main"] = rc
	mesh, err := superagent.NewMesh(cfg)
	if err != nil {
		tb.Fatal(err)
	}
	client, err := superagent.NewClient(mesh, "main")
	if err != nil {
		tb.Fatal(err)
	}
	return client
}

func reliabilitySession(tb testing.TB, ctx context.Context, client *superagent.Client, root, name string, turns, historyBytes uint64) *superagent.Session {
	tb.Helper()
	s, err := client.OpenSession(ctx, superagent.SessionID(name), superagent.SessionConfig{
		Directory: filepath.Join(root, "sessions"), MaxTurns: turns, MaxHistoryBytes: historyBytes,
	})
	if err != nil {
		tb.Fatal(err)
	}
	return s
}

type reliabilityCountedStream struct {
	superagent.ModelStream
	once sync.Once
	done func()
}

func (s *reliabilityCountedStream) Close() error {
	err := s.ModelStream.Close()
	s.once.Do(s.done)
	return err
}

// Exercise composition over multiple turns: scheduler permits, same-session
// retries/conflicts, abandoned observers, concurrent waiters and durable commits.
func TestReliabilityConcurrentSessionWaves(t *testing.T) {
	waves := 3
	if value := os.Getenv("SUPERAGENT_RELIABILITY_WAVES"); value != "" {
		var err error
		waves, err = strconv.Atoi(value)
		if err != nil || waves < 1 || waves > 32 {
			t.Fatal("SUPERAGENT_RELIABILITY_WAVES must be in [1,32]")
		}
	}
	ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), callerKey{}, superagent.SubjectID("alice")), 4*time.Minute)
	defer cancel()
	const sessions, slots = 6, 3
	root := t.TempDir()
	streams := make(map[superagent.RunID]*controlledStream)
	calls := make(chan superagent.ModelRequest, sessions)
	closed := make(chan struct{}, sessions*waves)
	var active, peak, dispatches atomic.Int32
	model := modelFunc(func(_ context.Context, req superagent.ModelRequest) (superagent.ModelStream, error) {
		n := active.Add(1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		dispatches.Add(1)
		calls <- req
		return &reliabilityCountedStream{ModelStream: streams[req.RunID], done: func() { active.Add(-1); closed <- struct{}{} }}, nil
	})
	client := reliabilityClient(t, root, model, &superagent.SessionSchedulingConfig{MaxActiveRuns: slots, MaxQueuedRuns: sessions, MaxQueueWait: 15 * time.Second})
	type intent struct {
		session, reopened *superagent.Session
		req               superagent.StartRequest
		cancel, closeObs  bool
	}
	intents := make(map[superagent.RunID]intent)
	byWave := make([][]superagent.RunID, waves)
	for i := range sessions {
		s := reliabilitySession(t, ctx, client, root, fmt.Sprintf("session-%d", i), uint64(waves), 8192)
		reopened := reliabilitySession(t, ctx, client, root, fmt.Sprintf("session-%d", i), uint64(waves), 8192)
		for wave := range waves {
			req := request(s.NewRunID())
			req.Input.Text = fmt.Sprintf("session=%d wave=%d", i, wave)
			stream := scripted()
			t.Cleanup(func() { _ = stream.Close() })
			streams[req.ID] = stream
			intents[req.ID] = intent{s, reopened, req, (i+wave)%2 == 0, (i+wave)%3 == 0}
			byWave[wave] = append(byWave[wave], req.ID)
		}
	}
	for wave, ids := range byWave {
		starts := make(chan error, sessions)
		for _, id := range ids {
			in := intents[id]
			go func() { _, err := in.session.Start(ctx, in.req); starts <- err }()
		}
		// All three slots must dispatch before any model is released.
		ready := make([]superagent.ModelRequest, slots)
		for i := range ready {
			ready[i] = recv(t, ctx, calls)
		}
		for i := range sessions {
			var call superagent.ModelRequest
			if i < slots {
				call = ready[i]
			} else {
				call = recv(t, ctx, calls)
			}
			in := intents[call.RunID]
			if call.Step != 1 || call.Messages[len(call.Messages)-1].User.Text != in.req.Input.Text {
				t.Fatalf("foreign or repeated model request: %+v", call)
			}
			run := client.Run(call.RunID)
			obs := observe(t, ctx, run)
			// The second Recv entry proves the oversized delta was published
			// after subscription and before Cancel.
			recv(t, ctx, streams[call.RunID].receiving)
			streams[call.RunID].events <- delta(strings.Repeat("x", 1024))
			recv(t, ctx, streams[call.RunID].receiving)
			if in.closeObs {
				if err := obs.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if retry, err := in.reopened.Start(ctx, in.req); err != nil || retry.ID() != run.ID() {
				t.Fatalf("same intent retry: %v, %v", retry, err)
			}
			changed := in.req
			changed.Input.Text += " changed"
			if _, err := in.reopened.Start(ctx, changed); !errors.Is(err, superagent.ErrStartConflict) {
				t.Fatalf("changed request: %v", err)
			}
			other := request(in.session.NewRunID())
			if _, err := in.reopened.Start(ctx, other); !errors.Is(err, superagent.ErrSessionBusy) {
				t.Fatalf("second intent in occupied session: %v", err)
			}
			type waited struct {
				result superagent.Result
				err    error
			}
			waits := make(chan waited, 3)
			for range cap(waits) {
				go func() { r, err := run.Wait(ctx); waits <- waited{r, err} }()
			}
			want := superagent.Succeeded
			if in.cancel {
				want = superagent.Cancelled
				if err := run.Cancel(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				streams[call.RunID].events <- completed(strings.Repeat("x", 1024))
			}
			first := recv(t, ctx, waits)
			if first.err != nil || first.result.RunID != call.RunID || first.result.Outcome != want || first.result.Messages[0].User.Text != in.req.Input.Text {
				t.Fatalf("terminal result: %+v, %v", first.result, first.err)
			}
			for range 2 {
				if got := recv(t, ctx, waits); got.err != nil || !reflect.DeepEqual(got.result, first.result) {
					t.Fatalf("concurrent Wait diverged: %+v", got)
				}
			}
			if !in.closeObs {
				for {
					_, err := obs.Recv()
					if err == nil {
						continue
					}
					if !errors.Is(err, superagent.ErrObserveOverflow) {
						t.Fatalf("stalled observer: %v", err)
					}
					break
				}
			}
			type committed struct {
				receipt superagent.SessionCommit
				err     error
			}
			commits := make(chan committed, 2)
			for _, s := range []*superagent.Session{in.session, in.reopened} {
				go func() { receipt, err := s.CommitRun(ctx, run.ID()); commits <- committed{receipt, err} }()
			}
			a, b := recv(t, ctx, commits), recv(t, ctx, commits)
			if a.err != nil || b.err != nil || a.receipt != b.receipt || a.receipt.RunID != call.RunID || a.receipt.Version != uint64(wave+1) || a.receipt.Digest == "" {
				t.Fatalf("concurrent commit: %+v / %+v", a, b)
			}
			turn, err := in.reopened.ReadTurn(ctx, uint64(wave+1))
			if err != nil || turn.Commit != a.receipt || turn.Outcome != want || !reflect.DeepEqual(turn.Stop, first.result.Stop) ||
				!reflect.DeepEqual(turn.Messages, first.result.Messages) {
				t.Fatalf("committed delta changed: %+v, %v", turn, err)
			}
			if pending, err := in.session.PendingRun(ctx); err != nil || pending != "" {
				t.Fatalf("pending %q: %v", pending, err)
			}
		}
		for range sessions {
			if err := recv(t, ctx, starts); err != nil {
				t.Fatal(err)
			}
			recv(t, ctx, closed)
		}
	}
	if dispatches.Load() != int32(sessions*waves) || peak.Load() != slots || active.Load() != 0 {
		t.Fatalf("dispatches=%d peak=%d active=%d", dispatches.Load(), peak.Load(), active.Load())
	}
	t.Logf("sessions=%d waves=%d dispatches=%d peak_model_streams=%d", sessions, waves, dispatches.Load(), peak.Load())
}

type reliabilityDisk struct{ Files, Bytes int64 }

func reliabilityDiskUsage(tb testing.TB, root string) reliabilityDisk {
	tb.Helper()
	var usage reliabilityDisk
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err == nil {
			usage.Files++
			usage.Bytes += info.Size()
		}
		return err
	})
	if err != nil {
		tb.Fatal(err)
	}
	return usage
}

func TestReliabilitySessionGrowthBoundary(t *testing.T) {
	ctx := hostContext(t, "alice")
	root := t.TempDir()
	var calls atomic.Int32
	client := reliabilityClient(t, root, modelFunc(func(context.Context, superagent.ModelRequest) (superagent.ModelStream, error) {
		calls.Add(1)
		return scripted(completed(strings.Repeat("a", 256))), nil
	}), nil)
	const turns = 8
	s := reliabilitySession(t, ctx, client, root, "bounded", turns, 900)
	var first superagent.SessionCommit
	var startUsage reliabilityDisk
	for i := range turns {
		req := request(s.NewRunID())
		run, err := s.Start(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		wait(t, ctx, run, superagent.Succeeded)
		receipt, err := s.CommitRun(ctx, req.ID)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first, startUsage = receipt, reliabilityDiskUsage(t, root)
		}
	}
	snapshot, err := s.Snapshot(ctx)
	encoded, marshalErr := json.Marshal(snapshot.Messages)
	if err != nil || marshalErr != nil || snapshot.Version != turns || snapshot.FirstVersion <= 1 || len(snapshot.Messages) < 2 || len(encoded) > 900 {
		t.Fatalf("history window: %+v bytes=%d, %v / %v", snapshot, len(encoded), err, marshalErr)
	}
	old, err := s.ReadTurn(ctx, 1)
	if err != nil || old.Commit != first {
		t.Fatalf("old turn was pruned: %+v, %v", old, err)
	}
	before := reliabilityDiskUsage(t, root)
	errorsCh := make(chan error, 24)
	for range cap(errorsCh) {
		go func() { _, err := s.Start(ctx, request(s.NewRunID())); errorsCh <- err }()
	}
	for range cap(errorsCh) {
		if err := recv(t, ctx, errorsCh); !errors.Is(err, superagent.ErrSessionCapacity) {
			t.Fatalf("capacity rejection: %v", err)
		}
	}
	after := reliabilityDiskUsage(t, root)
	if before != after || calls.Load() != turns {
		t.Fatalf("rejected starts grew state: %+v -> %+v, models=%d", before, after, calls.Load())
	}
	if pending, err := s.PendingRun(ctx); err != nil || pending != "" {
		t.Fatalf("pending after rejection: %q, %v", pending, err)
	}
	t.Logf("logical disk files/bytes: first=%+v capacity=%+v after_24_rejections=%+v; snapshot=%dB first_version=%d", startUsage, before, after, len(encoded), snapshot.FirstVersion)
}

func TestSessionVersionAndStopOutsideHistoryWindow(t *testing.T) {
	ctx := hostContext(t, "alice")
	root := t.TempDir()
	model := newProbe(map[superagent.RunID]*controlledStream{})
	client := reliabilityClient(t, root, model, nil)
	s := reliabilitySession(t, ctx, client, root, "limit", 2, 2)
	req := request(s.NewRunID())
	req.Budget.MaxOutputBytes = pointer(uint64(3))
	model.streams[req.ID] = scripted(completed("four"))
	run, err := s.Start(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	result := wait(t, ctx, run, superagent.BudgetExceeded)
	if result.Stop == nil || result.Stop.Code != superagent.StopModelOutputLimit || result.Stop.LimitBytes != 3 {
		t.Fatalf("unexpected budget stop: %+v", result.Stop)
	}
	if version, err := s.Version(ctx); err != nil || version != 0 {
		t.Fatalf("uncommitted version = %d, %v", version, err)
	}
	// Reopen from disk and save the original terminal checkpoint.
	reopened := reliabilitySession(t, ctx, reliabilityClient(t, root, model, nil), root, "limit", 2, 2)
	receipt, err := reopened.CommitPendingResult(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Snapshot(ctx); !errors.Is(err, superagent.ErrSessionHistoryLimit) {
		t.Fatalf("expected bounded snapshot to reject latest turn, got %v", err)
	}
	version, err := s.Version(ctx)
	if err != nil || version != 1 {
		t.Fatalf("committed version = %d, %v", version, err)
	}
	for range 2 {
		turn, err := s.ReadTurn(ctx, version)
		if err != nil || turn.Commit != receipt || turn.Outcome != result.Outcome || turn.Stop == nil || *turn.Stop != *result.Stop {
			t.Fatalf("reopened turn = %+v, stop = %+v, %v", turn, turn.Stop, err)
		}
		turn.Stop.LimitBytes++
	}
	if model.count.Load() != 1 {
		t.Fatal("reopening a terminal result replayed the model")
	}
	other := hostContext(t, "bob")
	if _, err := s.Version(other); !errors.Is(err, superagent.ErrSessionOwnership) {
		t.Fatalf("cross-subject version: %v", err)
	}
}
