//go:build darwin || linux

package consumer_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agent "github.com/shubolab/superagent"
)

type callerKey struct{}

func pointer[T any](v T) *T { return &v }

// This module supplies its own fixtures; it cannot import the repository's
// internal packages or the fixtures shared by its examples.
type adapter struct {
	calls, closes atomic.Uint64
	attempts      sync.Map
	held          chan struct{}
	denyRequests  bool
}

var _ agent.ModelAdapterClient = (*adapter)(nil)

func (a *adapter) Generate(ctx context.Context, modelID string, req agent.ModelRequest) (agent.ModelStream, error) {
	a.calls.Add(1)
	if a.denyRequests || modelID != "local-fixture-v1" {
		return nil, errors.New("unexpected external generation")
	}
	if user := req.Messages[len(req.Messages)-1].User; user != nil && user.Text == "hold" {
		return &stream{ctx: ctx, closed: make(chan struct{}), entered: a.held}, nil
	}
	if req.Step == 1 {
		if _, loaded := a.attempts.LoadOrStore(req.RunID, true); !loaded {
			return nil, agent.ErrModelRateLimited
		}
		return reply(ctx, agent.ModelReply{
			Finish: agent.ModelFinishToolCalls, Usage: &agent.Usage{InputTokens: 1, OutputTokens: 1},
			ToolCalls: []agent.ModelToolCall{{CallID: "read", Tool: "search", Arguments: json.RawMessage(`{"path":"docs/status.txt","query":"status"}`)}},
		}), nil
	}
	tool := req.Messages[len(req.Messages)-1].Tool
	if req.Step != 2 || tool == nil || tool.Result.CallID != "read" || tool.Result.Completion == nil || tool.Result.Completion.Outcome != agent.ToolSucceeded {
		return nil, errors.New("tool result did not cross the public boundary")
	}
	var report agent.SearchReport
	if err := json.Unmarshal([]byte(tool.Result.Completion.Content), &report); err != nil || len(report.Matches) != 1 {
		return nil, errors.New("unexpected search report")
	}
	return reply(ctx, agent.ModelReply{Finish: agent.ModelFinishStop, Text: report.Matches[0].Preview,
		Usage: &agent.Usage{InputTokens: 2, OutputTokens: 1}}), nil
}

func (a *adapter) Close(context.Context) error { a.closes.Add(1); return nil }

type stream struct {
	ctx     context.Context
	events  []agent.ModelEvent // Single Recv reader.
	closed  chan struct{}
	entered chan struct{}
	read    sync.Once
	close   sync.Once
}

func reply(ctx context.Context, value agent.ModelReply) *stream {
	return &stream{ctx: ctx, closed: make(chan struct{}), events: []agent.ModelEvent{
		{Kind: agent.ModelCompleted, Reply: &value},
	}}
}

func (s *stream) Recv() (agent.ModelEvent, error) {
	if s.entered != nil {
		s.read.Do(func() { close(s.entered) })
		select {
		case <-s.ctx.Done():
			return agent.ModelEvent{}, s.ctx.Err()
		case <-s.closed:
			return agent.ModelEvent{}, agent.ErrStreamClosed
		}
	}
	select {
	case <-s.ctx.Done():
		return agent.ModelEvent{}, s.ctx.Err()
	case <-s.closed:
		return agent.ModelEvent{}, agent.ErrStreamClosed
	default:
	}
	if len(s.events) == 0 {
		return agent.ModelEvent{}, io.EOF
	}
	event := s.events[0]
	s.events = s.events[1:]
	return event, nil
}

func (s *stream) Close() error { s.close.Do(func() { close(s.closed) }); return nil }

type countedTool struct {
	agent.Tool
	calls *atomic.Uint64
}

func (tool countedTool) Invoke(ctx context.Context, req agent.ToolRequest) (agent.ToolResult, error) {
	tool.calls.Add(1)
	return tool.Tool.Invoke(ctx, req)
}

type host struct {
	client   *agent.Client
	bindings *agent.ModelBindings
	model    *adapter
	tools    atomic.Uint64
	hooks    chan agent.RunMetadata
}

func newHost(t *testing.T, ctx context.Context, root string, denyRequests bool) *host {
	t.Helper()
	h := &host{model: &adapter{held: make(chan struct{}), denyRequests: denyRequests}, hooks: make(chan agent.RunMetadata, 8)}
	var opens atomic.Uint64
	bindings, err := agent.NewModelBindings(ctx, agent.ModelFactoryConfig{
		Providers: map[agent.ProviderRef]agent.ProviderConfig{"fixture": {Adapter: "custom"}},
		Models: map[agent.ModelRef]agent.ModelBindingConfig{
			"chat": {Provider: "fixture", ModelID: "local-fixture-v1"},
		},
		Adapters: map[string]agent.ModelAdapter{"custom": {
			DefaultEndpoint: "http://consumer.invalid", // Parsed by the factory; no HTTP client is used.
			Open: func(_ context.Context, connection agent.ProviderConnection) (agent.ModelAdapterClient, error) {
				opens.Add(1)
				if connection.Endpoint != "http://consumer.invalid" || connection.Credential != "" {
					return nil, errors.New("unexpected adapter connection")
				}
				return h.model, nil
			},
		}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.bindings = bindings
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := bindings.Close(cleanup); err != nil {
			t.Error(err)
		}
	})
	if opens.Load() != 1 || h.model.calls.Load() != 0 {
		t.Fatal("assembly should create one provider client without generating")
	}
	environment, err := agent.NewLocalReadEnvironment(map[agent.WorkspaceRef]agent.WorkspaceConfig{
		"fixture": {Root: filepath.Join(root, "workspace"), ReadPrefixes: []string{"docs"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	search := agent.NewBoundedFileSearch()
	// A durable session requires a receipt provider. Keep the journal outside
	// the counting wrapper so the registered Tool retains that capability.
	search.Tool, err = agent.NewLocalReceiptTool(filepath.Join(root, "receipts"), countedTool{Tool: search.Tool, calls: &h.tools})
	if err != nil {
		t.Fatal(err)
	}
	work := agent.EnvironmentRequirement{Ref: "files", Workspace: "fixture"}
	budget := agent.Budget{
		Timeout: pointer(10 * time.Second), MaxModelRequests: pointer(uint64(3)),
		MaxModelInputBytes: pointer(uint64(64 << 10)), MaxOutputBytes: pointer(uint64(4 << 10)),
		MaxToolRequests: pointer(uint64(1)), MaxToolScanBytes: pointer(uint64(1024)),
	}
	cfg := agent.MeshConfig{
		LocalModels:       bindings.LocalModels(),
		LocalTools:        map[agent.ToolRef]agent.LocalToolBinding{"search": search},
		LocalEnvironments: map[agent.EnvironmentRef]agent.EnvironmentProvider{"files": environment},
		LocalRunners: map[agent.RunnerRef]agent.RunnerConfig{"host": {
			AllowedModels: map[agent.SubjectID][]agent.ModelRef{"operator": {"chat"}},
			AllowedTools: map[agent.SubjectID]map[agent.ToolRef]agent.ToolPermission{
				"operator": {"search": {Environment: work, ReadPrefix: "docs"}},
			},
			DefaultBudget: budget, BudgetCaps: budget, ObserveBufferBytes: 16 << 10, ResultRetention: time.Minute,
			Recovery:   &agent.RecoveryConfig{Directory: filepath.Join(root, "runs"), BindingVersion: "consumer-v1", ReconcileTimeout: time.Second},
			ModelRetry: &agent.ModelRetryPolicy{MaxAttempts: 2, InitialBackoff: time.Millisecond, MaxBackoff: time.Millisecond},
			RunHook:    func(metadata agent.RunMetadata) { h.hooks <- metadata }, RunHookBuffer: 8,
		}},
		ResolveCaller: func(ctx context.Context) (agent.SubjectID, error) {
			subject, _ := ctx.Value(callerKey{}).(agent.SubjectID)
			if subject == "" {
				return "", agent.ErrAccessDenied
			}
			return subject, nil
		},
	}
	mesh, err := agent.NewMesh(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h.client, err = agent.NewClient(mesh, "host")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func receive[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		var zero T
		return zero
	}
}

func wait(t *testing.T, ctx context.Context, run *agent.Run, outcome agent.RunOutcome) agent.Result {
	t.Helper()
	result, err := run.Wait(ctx)
	if err != nil || result.RunID != run.ID() || result.Outcome != outcome {
		t.Fatalf("Wait: %+v, %v", result, err)
	}
	return result
}

func TestPublicHostAssemblyAndSessionReopen(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), callerKey{}, agent.SubjectID("operator")), 15*time.Second)
	defer cancel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "workspace", "docs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "workspace", "docs", "status.txt"), []byte("status=ready\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := newHost(t, ctx, root, false)
	if _, err := h.client.Start(context.WithValue(ctx, callerKey{}, agent.SubjectID("visitor")), agent.StartRequest{
		ID: "denied", Model: "chat", Input: agent.UserMessage{Text: "status"},
	}); !errors.Is(err, agent.ErrAccessDenied) || h.model.calls.Load() != 0 {
		t.Fatalf("unauthorized dispatch: %v, calls=%d", err, h.model.calls.Load())
	}
	sessionConfig := agent.SessionConfig{Directory: filepath.Join(root, "sessions"), MaxTurns: 3, MaxHistoryBytes: 8 << 10}
	session, err := h.client.OpenSession(ctx, "conversation", sessionConfig)
	if err != nil {
		t.Fatal(err)
	}
	run, err := session.Start(ctx, agent.StartRequest{ID: session.NewRunID(), Model: "chat", Input: agent.UserMessage{Text: "status"},
		Tools: []agent.ToolRef{"search"}, Environment: &agent.EnvironmentRequirement{Ref: "files", Workspace: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	observer, err := run.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	result := wait(t, ctx, run, agent.Succeeded)
	if result.Answer == nil || result.Answer.Text != "status=ready" || h.model.calls.Load() != 3 || h.tools.Load() != 1 ||
		!reflect.DeepEqual(result.Usage, &agent.Usage{InputTokens: 3, OutputTokens: 2}) {
		t.Fatalf("host policy composition: %+v, calls=%d, tools=%d", result, h.model.calls.Load(), h.tools.Load())
	}
	var events []agent.EventKind
	for {
		event, err := observer.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, event.Kind)
	}
	wantEvents := []agent.EventKind{agent.EventRunStarted, agent.EventMessageCompleted, agent.EventToolDispatched, agent.EventToolCompleted, agent.EventMessageCompleted, agent.EventRunFinished}
	if !reflect.DeepEqual(events, wantEvents) {
		t.Fatalf("observer lifecycle: %v", events)
	}
	for _, phase := range []agent.RunPhase{agent.RunActivated, agent.RunFinished} {
		metadata := receive(t, ctx, h.hooks)
		if metadata.RunID != run.ID() || metadata.Phase != phase || metadata.Origin != agent.RunFresh || metadata.Dropped != 0 ||
			(phase == agent.RunFinished && (metadata.Outcome != result.Outcome || !reflect.DeepEqual(metadata.Usage, result.Usage))) {
			t.Fatalf("host lifecycle hook: %+v", metadata)
		}
	}

	// Reassemble a new runner/provider against the same on-disk namespace before
	// committing. A retained terminal attachment must not send another request.
	reopened := newHost(t, ctx, root, true)
	other, err := reopened.client.OpenSession(ctx, "conversation", sessionConfig)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := other.Recover(ctx, run.ID())
	if err != nil {
		t.Fatal(err)
	}
	if recovered.ID() != run.ID() || !reflect.DeepEqual(wait(t, ctx, recovered, agent.Succeeded), result) || reopened.model.calls.Load() != 0 {
		t.Fatal("reassembly changed the original terminal result or regenerated it")
	}
	retained := receive(t, ctx, reopened.hooks)
	if retained.RunID != run.ID() || retained.Origin != agent.RunRetainedTerminal || retained.Phase != agent.RunRetained {
		t.Fatalf("retained terminal notification: %+v", retained)
	}
	commit, err := other.CommitRun(ctx, run.ID())
	if err != nil || commit.RunID != run.ID() || commit.Version != 1 || commit.Digest == "" {
		t.Fatalf("commit: %+v, %v", commit, err)
	}
	again, err := other.CommitRun(ctx, run.ID())
	if err != nil || again != commit {
		t.Fatalf("repeat commit: %+v, %v", again, err)
	}
	turn, err := other.ReadTurn(ctx, 1)
	if err != nil || turn.Commit != commit || !reflect.DeepEqual(turn.Messages, result.Messages) {
		t.Fatalf("committed turn: %+v, %v", turn, err)
	}
	if pending, err := other.PendingRun(ctx); err != nil || pending != "" {
		t.Fatalf("pending after commit: %q, %v", pending, err)
	}
	openedAgain, err := reopened.client.OpenSession(ctx, "conversation", sessionConfig)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot, err := openedAgain.Snapshot(ctx); err != nil || snapshot.Version != 1 || !reflect.DeepEqual(snapshot.Messages, result.Messages) {
		t.Fatalf("reopened history: %+v, %v", snapshot, err)
	}

	// Dropping observation only closes that subscription. Cancellation still
	// reaches the model stream through the host's independently retained handle.
	held, err := h.client.Start(ctx, agent.StartRequest{ID: "cancel", Model: "chat", Input: agent.UserMessage{Text: "hold"}})
	if err != nil {
		t.Fatal(err)
	}
	receive(t, ctx, h.model.held)
	closedObserver, err := held.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := closedObserver.Close(); err != nil {
		t.Fatal(err)
	}
	if err := held.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	if stopped := wait(t, ctx, held, agent.Cancelled); stopped.Stop == nil || stopped.Stop.Code != agent.StopCancelled {
		t.Fatalf("cancel: %+v", stopped)
	}
	for range 2 {
		receive(t, ctx, h.hooks)
	}
	if h.model.calls.Load() != 4 || reopened.model.calls.Load() != 0 || reopened.tools.Load() != 0 {
		t.Fatal("host teardown or recovery dispatched extra work")
	}
	if err := h.bindings.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.bindings.Close(ctx); err != nil || h.model.closes.Load() != 1 {
		t.Fatalf("provider cleanup: %v, closes=%d", err, h.model.closes.Load())
	}
}
