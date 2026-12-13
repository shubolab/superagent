package runner

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/shubolab/superagent/internal/contract"
	"github.com/shubolab/superagent/schedule"
)

type state struct {
	request       contract.StartRequest
	budget        limits
	deadline      time.Time
	compaction    *compactionState
	checkpoint    *runCheckpoint
	checkpointErr error
	permit        *schedule.Permit
	ctx           context.Context
	cancel        context.CancelFunc
	done          chan struct{}
	lifecycle     *runLifecycle

	mu          sync.Mutex
	finishedAt  time.Time
	result      contract.Result
	events      observationBuffer
	step        uint32
	messages    []contract.Message
	steers      []contract.UserMessage
	activeCall  contract.CallID
	stopOutcome contract.RunOutcome
	stop        *contract.StopDetail
	usage       *contract.Usage
}

func newState(req contract.StartRequest, budget limits, deadline time.Time, bufferBytes uint64) *state {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	input := req.Input
	s := &state{
		request: req, budget: budget, deadline: deadline, ctx: ctx, cancel: cancel,
		done: make(chan struct{}), events: newObservationBuffer(req.ID, bufferBytes),
		messages: []contract.Message{{User: &input}},
	}
	s.events.publish(contract.Event{Kind: contract.EventRunStarted})
	return s
}

func (s *state) expired(now time.Time, retention time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.finishedAt.IsZero() && !now.Before(s.finishedAt.Add(retention))
}

func (s *state) runningLocked() bool {
	if s.result.Outcome != "" || s.stop != nil || s.checkpointErr != nil {
		return false
	}
	if !time.Now().Before(s.deadline) {
		s.stopLocked(contract.TimedOut, contract.StopDeadline)
		return false
	}
	return true
}

func (s *state) stopLocked(outcome contract.RunOutcome, code contract.StopCode) {
	s.stopOutcome = outcome
	s.stop = &contract.StopDetail{Code: code, Step: s.step, CallID: s.activeCall}
	if !s.saveLocked() {
		return
	}
	if outcome != contract.TimedOut {
		s.cancel()
	}
	if s.activeCall == "" {
		s.finishLocked(outcome, nil, nil, s.stop)
	}
}

func (s *state) finishLocked(outcome contract.RunOutcome, answer *contract.AssistantMessage, usage *contract.Usage, stop *contract.StopDetail) {
	s.applySteersLocked()
	s.messages = withoutContinuations(s.messages)
	if d := s.checkpoint; d != nil && d.data.Pending != nil && d.data.Pending.Continuation != nil {
		d.data.Pending = copyValue(d.data.Pending)
		d.data.Pending.Continuation = nil
	}
	result := contract.Result{
		RunID: s.request.ID, Outcome: outcome, Answer: answer, Usage: copyValue(usage), Stop: stop,
		Messages: s.messages,
	}
	if answer != nil {
		result.Messages = append(result.Messages, contract.Message{Assistant: answer})
		if !s.request.Takeover {
			s.publishAnswerLocked(answer)
		}
	}
	s.result = result
	// Runs which may hold environment resources publish after their bounded cleanup attempt.
	if len(s.request.Tools) == 0 {
		s.publishFinishedLocked("")
	}
}

func withoutContinuations(messages []contract.Message) []contract.Message {
	var clean []contract.Message
	for i, m := range messages {
		if m.Assistant == nil || m.Assistant.Continuation == nil {
			continue
		}
		if clean == nil {
			clean = slices.Clone(messages)
		}
		clean[i].Assistant = copyValue(m.Assistant)
		clean[i].Assistant.Continuation = nil
	}
	if clean == nil {
		return messages
	}
	return clean
}

func (s *state) publishAnswerLocked(answer *contract.AssistantMessage) {
	s.events.publish(contract.Event{
		Kind: contract.EventMessageCompleted, Step: s.step, Message: &contract.AssistantPreview{Text: answer.Text},
	})
}

func (s *state) publishFinishedLocked(cleanup contract.CleanupStatus) {
	if s.checkpointErr != nil {
		return
	}
	s.result.Cleanup = cleanup
	if s.compaction != nil {
		s.result.ContextCompactions = s.compaction.diagnostics
	}
	now := time.Now()
	if d := s.checkpoint; d != nil {
		d.data.Result, d.data.FinishedAt = &s.result, now
		if !s.saveLocked() {
			return
		}
		if d.lock != nil {
			_ = d.lock.Close()
		}
	}
	s.finishedAt = now
	if s.request.Takeover && s.result.Answer != nil {
		s.publishAnswerLocked(s.result.Answer)
	}
	s.events.publish(contract.Event{Kind: contract.EventRunFinished, Outcome: s.result.Outcome})
	if s.result.Outcome != contract.TimedOut {
		s.cancel()
	}
	s.releasePermitLocked()
	s.completeRunHookLocked()
	close(s.done)
}

func (s *state) attachPermit(permit *schedule.Permit) {
	if permit != nil {
		permit.Attach()
		s.permit = permit
	}
}

func (s *state) releasePermitLocked() {
	if s.permit != nil {
		s.permit.Release()
		s.permit = nil
	}
}
