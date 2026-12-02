package runner

import (
	"errors"
	"sync"
	"time"

	"github.com/shubolab/superagent/internal/contract"
)

// Lifecycle state is installed before generation/lease renewal and completed
// under s.mu at the same boundary as done, including checkpoint failure paths.
type runLifecycle struct {
	activated contract.RunMetadata
	dispatch  *runHookDispatcher
}

// watchRun is called under r.mu, before generation starts. Retained terminal
// reads have one notification and never start generation or an activation span.
func (r *Runner) watchRun(s *state, subject contract.SubjectID, origin contract.RunOrigin) {
	if r.runHooks == nil {
		return
	}
	event := contract.RunMetadata{
		Runner: r.ref, Subject: subject, RunID: s.request.ID, Model: s.request.Model,
		Origin: origin, Phase: contract.RunActivated, At: time.Now(),
	}
	if origin == contract.RunRetainedTerminal {
		event.Phase = contract.RunRetained
		s.fillRunMetadata(&event)
		r.runHooks.emit(event)
		return
	}
	s.lifecycle = &runLifecycle{activated: event, dispatch: r.runHooks}
	r.runHooks.emit(event)
}

func callRunHook(hook contract.RunHook, event contract.RunMetadata) {
	defer func() { _ = recover() }()
	hook(event)
}

func (s *state) completeRunHookLocked() {
	if s.lifecycle == nil {
		return
	}
	now := time.Now()
	event := s.lifecycle.activated
	event.Phase, event.At = contract.RunFinished, now
	event.Elapsed = now.Sub(s.lifecycle.activated.At)
	s.fillRunMetadata(&event)
	s.lifecycle.dispatch.emit(event)
	s.lifecycle = nil
}

func (s *state) fillRunMetadata(event *contract.RunMetadata) {
	event.Step = s.step
	usage := s.usage
	if s.checkpointErr == nil && s.result.Usage != nil {
		usage = s.result.Usage
	}
	event.Usage = copyValue(usage)
	event.Cleanup = s.result.Cleanup
	if s.checkpointErr != nil {
		event.Failure = contract.RunRecoveryStorageFailure
		if errors.Is(s.checkpointErr, contract.ErrRecoveryOwnershipLost) {
			event.Failure = contract.RunOwnershipLost
		}
		return
	}
	event.Outcome = s.result.Outcome
	if s.result.Stop != nil {
		event.Stop = s.result.Stop.Code
	}
}

// At most one worker per Runner. It exits when idle; a blocked callback retains
// only that worker and a fixed-size ring, never a goroutine per event or Run.
type runHookDispatcher struct {
	mu      sync.Mutex
	hook    contract.RunHook
	queue   []contract.RunMetadata
	head    int
	size    int
	active  bool
	dropped uint64
}

func newRunHookDispatcher(hook contract.RunHook, capacity int) *runHookDispatcher {
	if hook == nil {
		return nil
	}
	if capacity == 0 {
		capacity = 64
	}
	return &runHookDispatcher{hook: hook, queue: make([]contract.RunMetadata, capacity)}
}

func (d *runHookDispatcher) emit(event contract.RunMetadata) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.size == len(d.queue) {
		d.dropped++
		return
	}
	d.queue[(d.head+d.size)%len(d.queue)] = event
	d.size++
	if !d.active {
		d.active = true
		go d.deliver()
	}
}

func (d *runHookDispatcher) deliver() {
	for {
		d.mu.Lock()
		if d.size == 0 {
			d.active = false
			d.mu.Unlock()
			return
		}
		event := d.queue[d.head]
		event.Dropped, d.dropped = d.dropped, 0
		d.queue[d.head] = contract.RunMetadata{}
		d.head = (d.head + 1) % len(d.queue)
		d.size--
		d.mu.Unlock()
		callRunHook(d.hook, event)
	}
}
