package runner

import (
	"context"
	"encoding/json"
	"io"
	"slices"

	"github.com/shubolab/superagent/internal/contract"
)

type queuedEvent struct {
	event contract.Event
	bytes uint64
}

// All observers read the same contiguous suffix under the Run state lock.
type observationBuffer struct {
	id       contract.RunID
	capacity uint64
	bytes    uint64
	seq      uint64
	queue    []queuedEvent
	changed  chan struct{}
	discard  bool
}

func newObservationBuffer(id contract.RunID, capacity uint64) observationBuffer {
	return observationBuffer{id: id, capacity: capacity}
}

func (b *observationBuffer) publish(event contract.Event) {
	if b.discard {
		return
	}
	b.seq++
	event.RunID = b.id
	event.Seq = b.seq
	defer b.signal()

	// A single oversized event breaks continuity. Subsequent events still fit
	// and start a new suffix with their original sequence numbers.
	var encoded []byte
	if uint64(len(b.id)) <= b.capacity && uint64(len(event.TextDelta)) <= b.capacity &&
		(event.Message == nil || uint64(len(event.Message.Text)) <= b.capacity) {
		encoded, _ = json.Marshal(event)
	}
	size := uint64(len(encoded))
	if size == 0 || size > b.capacity {
		b.queue = nil
		b.bytes = 0
		return
	}
	for b.bytes > b.capacity-size {
		b.bytes -= b.queue[0].bytes
		b.queue[0] = queuedEvent{}
		b.queue = b.queue[1:]
	}
	b.queue = append(b.queue, queuedEvent{event: event, bytes: size})
	b.bytes += size
}

func (b *observationBuffer) abandon() {
	b.discard = true
	b.queue = nil
	b.bytes = 0
	b.signal()
}

func (b *observationBuffer) signal() {
	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
}

type observer struct {
	run    *state
	ctx    context.Context
	cursor uint64 // Last delivered sequence, or the sequence just before the retained tail.
	closed bool
	done   chan struct{}
}

func (s *state) observe(ctx context.Context) (*observer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Reconnecting just after an oversized event waits for the next event.
	cursor := s.events.seq - uint64(len(s.events.queue))
	return &observer{run: s, ctx: ctx, cursor: cursor, done: make(chan struct{})}, nil
}

func (o *observer) Recv() (contract.Event, error) {
	for {
		event, err, changed := o.next()
		if changed == nil {
			return event, err
		}
		select {
		case <-changed:
		case <-o.ctx.Done():
		case <-o.done:
		case <-o.run.done:
		}
	}
}

func (o *observer) next() (contract.Event, error, <-chan struct{}) {
	s := o.run
	s.mu.Lock()
	defer s.mu.Unlock()
	b := &s.events
	evicted := b.seq - uint64(len(b.queue))
	switch {
	case o.closed:
		return contract.Event{}, contract.ErrStreamClosed, nil
	case o.ctx.Err() != nil:
		return contract.Event{}, o.ctx.Err(), nil
	case s.checkpointErr != nil:
		return contract.Event{}, s.checkpointErr, nil
	case o.cursor < evicted || (!s.finishedAt.IsZero() && len(b.queue) == 0):
		return contract.Event{}, contract.ErrObserveOverflow, nil
	case o.cursor < b.seq:
		event := b.queue[o.cursor-evicted].event
		o.cursor++
		event.Tool = copyValue(event.Tool)
		event.Message = copyValue(event.Message)
		if event.Message != nil {
			event.Message.Calls = slices.Clone(event.Message.Calls)
		}
		return event, nil, nil
	case !s.finishedAt.IsZero():
		return contract.Event{}, io.EOF, nil
	default:
		if b.changed == nil {
			b.changed = make(chan struct{})
		}
		return contract.Event{}, nil, b.changed
	}
}

func (o *observer) Close() error {
	s := o.run
	s.mu.Lock()
	defer s.mu.Unlock()
	if !o.closed {
		o.closed = true
		close(o.done)
	}
	return nil
}
