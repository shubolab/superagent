package runner

import (
	"errors"
	"time"

	"github.com/shubolab/superagent/internal/contract"
)

var (
	errModelRequestsExhausted = errors.New("model request budget exhausted")
	errModelInputExhausted    = errors.New("model input budget exhausted")
	errModelOpenStopped       = errors.New("model dispatch stopped")
)

func validModelRetry(p contract.ModelRetryPolicy) bool {
	if p.MaxAttempts <= 1 {
		return p.InitialBackoff == 0 && p.MaxBackoff == 0
	}
	return p.MaxAttempts <= 10 && p.InitialBackoff > 0 &&
		p.InitialBackoff <= p.MaxBackoff && p.MaxBackoff <= time.Minute
}

// Only a single wrapping chain ending in an explicit rejection is sufficient.
// Joined errors may also describe an unknown outcome and are never retried.
func retryableModelOpen(err error) bool {
	for err != nil {
		if err == contract.ErrModelRateLimited || err == contract.ErrModelOverloaded {
			return true
		}
		wrapped, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = wrapped.Unwrap()
	}
	return false
}

func modelAttemptBudget(balance limits, input uint64) error {
	if balance.ModelRequests == 0 {
		return errModelRequestsExhausted
	}
	if input > balance.ModelInput {
		return errModelInputExhausted
	}
	return nil
}

// openModel owns every external generation attempt, including summaries.
// Keep the durable in-flight marker throughout backoff: a new process must stop
// at that marker, even if the live process had received a safe rejection.
func (r *Runner) openModel(s *state, subject contract.SubjectID, req contract.ModelRequest, input uint64, balance *limits) (contract.ModelStream, error) {
	attempts := max(r.modelRetry.MaxAttempts, 1)
	delay := r.modelRetry.InitialBackoff
	for attempt := uint32(1); ; attempt++ {
		if err := s.ctx.Err(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		running := s.runningLocked()
		s.mu.Unlock()
		if !running {
			return nil, errModelOpenStopped
		}
		if err := modelAttemptBudget(*balance, input); err != nil {
			return nil, err
		}
		balance.ModelRequests--
		balance.ModelInput -= input
		if !s.recordModelIntent(req.Step, *balance) {
			return nil, errModelOpenStopped
		}
		if err := s.ctx.Err(); err != nil {
			return nil, err
		}
		snapshot := req
		if attempts > 1 || s.compaction != nil {
			snapshot = measurementSnapshot(req)
		}
		stream, err := r.open(s.ctx, subject, snapshot)
		if stream != nil || !retryableModelOpen(err) || attempt == attempts {
			return stream, err
		}
		if err := modelAttemptBudget(*balance, input); err != nil {
			return nil, err
		}
		timer := time.NewTimer(delay)
		select {
		case <-s.ctx.Done():
			timer.Stop()
			return nil, s.ctx.Err()
		case <-timer.C:
		}
		delay = min(delay*2, r.modelRetry.MaxBackoff)
	}
}

func (s *state) failModelOpen(err error) {
	switch {
	case errors.Is(err, errModelRequestsExhausted):
		s.failModel(contract.BudgetExceeded, contract.StopModelRequestLimit, s.budget.ModelRequests)
	case errors.Is(err, errModelInputExhausted):
		s.failModel(contract.BudgetExceeded, contract.StopModelInputLimit, s.budget.ModelInput)
	default:
		s.failAdapter(err)
	}
}
