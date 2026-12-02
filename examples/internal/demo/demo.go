// Package demo contains the offline fixtures shared by the runnable examples.
package demo

import (
	"context"
	"io"
	"sync"
	"time"

	agent "github.com/shubolab/superagent"
)

const Subject agent.SubjectID = "developer"

type callerKey struct{}

// WithCaller simulates an identity already authenticated by this local host.
// A real host must derive this value from its own authentication boundary.
func WithCaller(ctx context.Context, subject agent.SubjectID) context.Context {
	return context.WithValue(ctx, callerKey{}, subject)
}

func Ptr[T any](value T) *T { return &value }

type ModelFunc func(context.Context, agent.ModelRequest) (agent.ModelStream, error)

func (f ModelFunc) Generate(ctx context.Context, req agent.ModelRequest) (agent.ModelStream, error) {
	return f(ctx, req)
}

func Config(model agent.ModelProvider) agent.MeshConfig {
	budget := agent.Budget{
		Timeout: Ptr(30 * time.Second), MaxModelRequests: Ptr(uint64(2)),
		MaxModelInputBytes: Ptr(uint64(64 << 10)), MaxOutputBytes: Ptr(uint64(8 << 10)),
		MaxToolRequests: Ptr(uint64(1)), MaxToolScanBytes: Ptr(uint64(1024)),
	}
	return agent.MeshConfig{
		LocalModels: map[agent.ModelRef]agent.ModelProvider{"offline": model},
		LocalRunners: map[agent.RunnerRef]agent.RunnerConfig{"local": {
			AllowedModels: map[agent.SubjectID][]agent.ModelRef{Subject: {"offline"}},
			DefaultBudget: budget, BudgetCaps: budget,
			ObserveBufferBytes: 16 << 10, ResultRetention: time.Minute,
		}},
		ResolveCaller: func(ctx context.Context) (agent.SubjectID, error) {
			subject, _ := ctx.Value(callerKey{}).(agent.SubjectID)
			if subject == "" {
				return "", agent.ErrAccessDenied
			}
			return subject, nil
		},
	}
}

func Client(cfg agent.MeshConfig) (*agent.Client, error) {
	mesh, err := agent.NewMesh(cfg)
	if err != nil {
		return nil, err
	}
	return agent.NewClient(mesh, "local")
}

// Reply emits optional display deltas, followed by the authoritative completion.
func Reply(ctx context.Context, reply agent.ModelReply, chunks ...string) agent.ModelStream {
	events := make([]agent.ModelEvent, 0, len(chunks)+1)
	for _, chunk := range chunks {
		events = append(events, agent.ModelEvent{Kind: agent.ModelTextDelta, TextDelta: chunk})
	}
	events = append(events, agent.ModelEvent{Kind: agent.ModelCompleted, Reply: &reply})
	return &replyStream{ctx: ctx, events: events, closed: make(chan struct{})}
}

type replyStream struct {
	ctx    context.Context
	events []agent.ModelEvent // Only Recv reads or advances this slice.
	closed chan struct{}
	once   sync.Once
}

func (s *replyStream) Recv() (agent.ModelEvent, error) {
	select {
	case <-s.closed:
		return agent.ModelEvent{}, agent.ErrStreamClosed
	case <-s.ctx.Done():
		return agent.ModelEvent{}, s.ctx.Err()
	default:
	}
	if len(s.events) == 0 {
		return agent.ModelEvent{}, io.EOF
	}
	event := s.events[0]
	s.events = s.events[1:]
	if event.Kind == agent.ModelTextDelta {
		// Make incremental display visible while keeping the model offline.
		timer := time.NewTimer(60 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-s.closed:
			return agent.ModelEvent{}, agent.ErrStreamClosed
		case <-s.ctx.Done():
			return agent.ModelEvent{}, s.ctx.Err()
		}
	}
	return event, nil
}

func (s *replyStream) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}
