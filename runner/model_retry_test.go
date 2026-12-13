package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shubolab/superagent/internal/contract"
)

func retryPolicy() *contract.ModelRetryPolicy {
	return &contract.ModelRetryPolicy{MaxAttempts: 3, InitialBackoff: 100 * time.Millisecond, MaxBackoff: 150 * time.Millisecond}
}

func retryConfig(p *contract.ModelRetryPolicy) contract.RunnerConfig {
	b := contract.Budget{Timeout: ptr(time.Minute), MaxModelRequests: ptr(uint64(5)),
		MaxModelInputBytes: ptr(uint64(8192)), MaxOutputBytes: ptr(uint64(1024))}
	return contract.RunnerConfig{ModelRetry: p, AllowedModels: map[contract.SubjectID][]contract.ModelRef{"owner": {"chat"}},
		DefaultBudget: b, BudgetCaps: b, ObserveBufferBytes: 4096, ResultRetention: time.Minute}
}

func newRetryRunner(t *testing.T, cfg contract.RunnerConfig, open OpenModel) *Runner {
	t.Helper()
	r, err := New(cfg, map[contract.ModelRef]struct{}{"chat": {}}, open)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func retryRequest() contract.ModelRequest {
	return contract.ModelRequest{RunID: "run", Model: "chat", Step: 1, Instruction: "instruction",
		Messages: []contract.Message{{User: &contract.UserMessage{Text: "input"}}}, MaxOutputBytes: 1024}
}

func retryRunState(t *testing.T, req contract.ModelRequest, requests, input uint64) (*state, limits) {
	t.Helper()
	b := limits{Timeout: time.Minute, ModelRequests: requests, ModelInput: input, Output: 1024}
	s := newState(contract.StartRequest{ID: req.RunID, Model: req.Model, Input: *req.Messages[0].User}, b, time.Now().Add(b.Timeout), 4096)
	s.step = req.Step
	t.Cleanup(s.cancel)
	return s, b
}

type retryStream struct {
	recv   func() (contract.ModelEvent, error)
	closed atomic.Int32
}

func (s *retryStream) Recv() (contract.ModelEvent, error) { return s.recv() }
func (s *retryStream) Close() error {
	s.closed.Add(1)
	return nil
}

func retryCompletion() *retryStream {
	return &retryStream{recv: func() (contract.ModelEvent, error) {
		return contract.ModelEvent{Kind: contract.ModelCompleted, Reply: &contract.ModelReply{Finish: contract.ModelFinishStop, Text: "done"}}, nil
	}}
}

func TestModelRetryConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    contract.ModelRetryPolicy
		ok   bool
	}{
		{"zero", contract.ModelRetryPolicy{}, true},
		{"one", contract.ModelRetryPolicy{MaxAttempts: 1}, true},
		{"enabled", *retryPolicy(), true},
		{"maximum", contract.ModelRetryPolicy{MaxAttempts: 10, InitialBackoff: time.Minute, MaxBackoff: time.Minute}, true},
		{"too many", contract.ModelRetryPolicy{MaxAttempts: 11, InitialBackoff: time.Second, MaxBackoff: time.Second}, false},
		{"disabled delay", contract.ModelRetryPolicy{InitialBackoff: time.Second, MaxBackoff: time.Second}, false},
		{"zero delay", contract.ModelRetryPolicy{MaxAttempts: 2}, false},
		{"negative delay", contract.ModelRetryPolicy{MaxAttempts: 2, InitialBackoff: -1, MaxBackoff: time.Second}, false},
		{"inverted", contract.ModelRetryPolicy{MaxAttempts: 2, InitialBackoff: time.Second, MaxBackoff: time.Millisecond}, false},
		{"unbounded delay", contract.ModelRetryPolicy{MaxAttempts: 2, InitialBackoff: time.Second, MaxBackoff: time.Minute + 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(retryConfig(&tc.p), map[contract.ModelRef]struct{}{"chat": {}}, func(context.Context, contract.SubjectID, contract.ModelRequest) (contract.ModelStream, error) {
				return nil, nil
			})
			if (err == nil) != tc.ok || (!tc.ok && !errors.Is(err, contract.ErrInvalidConfiguration)) {
				t.Fatalf("New = %v, valid=%v", err, tc.ok)
			}
		})
	}
	p := retryPolicy()
	r := newRetryRunner(t, retryConfig(p), func(context.Context, contract.SubjectID, contract.ModelRequest) (contract.ModelStream, error) {
		return nil, nil
	})
	want := *p
	*p = contract.ModelRetryPolicy{}
	if r.modelRetry != want {
		t.Fatal("configuration was not copied")
	}
}

func TestModelRetryDefaultSingleAttempt(t *testing.T) {
	for _, p := range []*contract.ModelRetryPolicy{nil, {}, {MaxAttempts: 1}} {
		var calls int
		r := newRetryRunner(t, retryConfig(p), func(context.Context, contract.SubjectID, contract.ModelRequest) (contract.ModelStream, error) {
			calls++
			return nil, contract.ErrModelRateLimited
		})
		req := retryRequest()
		s, balance := retryRunState(t, req, 5, 8192)
		n, _ := inputSize(req, balance.ModelInput)
		r.modelReply(s, "owner", req, n, &balance, nil)
		if calls != 1 || balance.ModelRequests != 4 || balance.ModelInput != 8192-n || s.result.Stop.Code != contract.StopModelRateLimited {
			t.Fatalf("calls=%d, balance=%+v, result=%+v", calls, balance, s.result)
		}
	}
}

func TestModelRetryChargesAndFreezesEachAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls int
		var deadlines []time.Time
		var times []time.Duration
		started := time.Now()
		req := retryRequest()
		req.Context = &contract.ModelContextOptions{Summary: []contract.ContextSummaryEntry{{Text: "summary", Sources: []contract.ContextSourceRef{"ref"}}}}
		req.Tools = []contract.ModelTool{{Ref: "tool", InputSchema: []byte(`{}`)}}
		original := measurementSnapshot(req)
		s, balance := retryRunState(t, req, 5, 8192)
		n, _ := inputSize(req, balance.ModelInput)
		r := newRetryRunner(t, retryConfig(retryPolicy()), func(ctx context.Context, subject contract.SubjectID, got contract.ModelRequest) (contract.ModelStream, error) {
			calls++
			deadline, _ := ctx.Deadline()
			deadlines = append(deadlines, deadline)
			times = append(times, time.Since(started))
			if subject != "owner" || !reflect.DeepEqual(got, original) || balance.ModelRequests != 5-uint64(calls) || balance.ModelInput != 8192-n*uint64(calls) {
				t.Errorf("attempt %d: request=%+v balance=%+v", calls, got, balance)
			}
			got.Messages[0].User.Text = "provider mutation"
			got.Context.Summary[0].Sources[0] = "changed"
			got.Tools[0].InputSchema[0] = '['
			switch calls {
			case 1:
				return nil, contract.ErrModelRateLimited
			case 2:
				return nil, fmt.Errorf("provider: %w", contract.ErrModelOverloaded)
			default:
				return retryCompletion(), nil
			}
		})
		reply, output := r.modelReply(s, "owner", req, n, &balance, nil)
		if calls != 3 || reply == nil || reply.Text != "done" || output != 4 || !reflect.DeepEqual(req, original) {
			t.Fatalf("calls=%d, reply=%+v, output=%d, request=%+v", calls, reply, output, req)
		}
		if !reflect.DeepEqual(times, []time.Duration{0, 100 * time.Millisecond, 250 * time.Millisecond}) {
			t.Fatalf("backoff=%v", times)
		}
		for _, d := range deadlines {
			if !d.Equal(s.deadline) {
				t.Fatalf("attempt changed original deadline: %v != %v", d, s.deadline)
			}
		}
	})
}

func TestModelRetryBudgetAndExhaustionStops(t *testing.T) {
	for _, tc := range []struct {
		name     string
		requests uint64
		inputs   uint64
		attempts uint32
		calls    int
		outcome  contract.RunOutcome
		stop     contract.StopCode
	}{
		{"requests", 2, 5, 3, 2, contract.BudgetExceeded, contract.StopModelRequestLimit},
		{"input", 5, 2, 3, 2, contract.BudgetExceeded, contract.StopModelInputLimit},
		{"no input", 5, 0, 3, 0, contract.BudgetExceeded, contract.StopModelInputLimit},
		{"no requests", 0, 5, 3, 0, contract.BudgetExceeded, contract.StopModelRequestLimit},
		{"last error", 5, 5, 3, 3, contract.Failed, contract.StopModelOverloaded},
		{"last attempt also uses budget", 2, 2, 2, 2, contract.Failed, contract.StopModelOverloaded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				req := retryRequest()
				n, _ := inputSize(req, 8192)
				s, balance := retryRunState(t, req, tc.requests, n*tc.inputs)
				p := retryPolicy()
				p.MaxAttempts = tc.attempts
				calls := 0
				r := newRetryRunner(t, retryConfig(p), func(context.Context, contract.SubjectID, contract.ModelRequest) (contract.ModelStream, error) {
					calls++
					if calls == 1 {
						return nil, contract.ErrModelRateLimited
					}
					return nil, contract.ErrModelOverloaded
				})
				r.modelReply(s, "owner", req, n, &balance, nil)
				if calls != tc.calls || s.result.Outcome != tc.outcome || s.result.Stop == nil || s.result.Stop.Code != tc.stop ||
					balance.ModelRequests != tc.requests-uint64(calls) || balance.ModelInput != n*(tc.inputs-uint64(calls)) {
					t.Fatalf("calls=%d balance=%+v outcome=%s stop=%+v", calls, balance, s.result.Outcome, s.result.Stop)
				}
			})
		})
	}
}

func TestModelRetryRejectsOtherOpenErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		stop contract.StopCode
	}{
		{contract.ErrModelAuthFailed, contract.StopModelAuthFailed},
		{contract.ErrModelPaymentRequired, contract.StopModelPaymentRequired},
		{contract.ErrModelNotFound, contract.StopModelNotFound},
		{contract.ErrModelRefused, contract.StopModelRefused},
		{contract.ErrModelPaused, contract.StopModelPaused},
		{contract.ErrModelContinuationChanged, contract.StopModelContinuationChanged},
		{contract.ErrModelResponseProtocol, contract.StopModelProtocol},
		{contract.ErrModelResponseTruncated, contract.StopModelTruncated},
		{contract.ErrModelInputLimit, contract.StopModelInputLimit},
		{contract.ErrContextInputChanged, contract.StopContextInputChanged},
		{context.DeadlineExceeded, contract.StopModelFailure},
		{context.Canceled, contract.StopModelFailure},
		{&net.OpError{Op: "read", Err: io.ErrUnexpectedEOF}, contract.StopModelFailure},
		{errors.New("unknown request outcome"), contract.StopModelFailure},
		{errors.Join(contract.ErrModelRateLimited, io.ErrUnexpectedEOF), contract.StopModelRateLimited},
		{nil, contract.StopModelFailure},
	} {
		t.Run(fmt.Sprint(tc.err), func(t *testing.T) {
			calls := 0
			r := newRetryRunner(t, retryConfig(retryPolicy()), func(context.Context, contract.SubjectID, contract.ModelRequest) (contract.ModelStream, error) {
				calls++
				return nil, tc.err
			})
			req := retryRequest()
			s, balance := retryRunState(t, req, 5, 8192)
			n, _ := inputSize(req, balance.ModelInput)
			r.modelReply(s, "owner", req, n, &balance, nil)
			if calls != 1 || s.result.Stop.Code != tc.stop {
				t.Fatalf("calls=%d, stop=%+v", calls, s.result.Stop)
			}
		})
	}
}

func TestModelRetryNeverResendsAStream(t *testing.T) {
	for _, openErr := range []error{nil, contract.ErrModelRateLimited} {
		for _, recvErr := range []error{contract.ErrModelRateLimited, contract.ErrModelOverloaded, io.EOF, contract.ErrModelResponseProtocol} {
			for _, draft := range []bool{false, true} {
				t.Run(fmt.Sprintf("open=%v/recv=%v/draft=%v", openErr, recvErr, draft), func(t *testing.T) {
					calls, reads := 0, 0
					stream := &retryStream{recv: func() (contract.ModelEvent, error) {
						reads++
						if draft && reads == 1 {
							return contract.ModelEvent{Kind: contract.ModelTextDelta, TextDelta: "draft"}, nil
						}
						return contract.ModelEvent{}, recvErr
					}}
					r := newRetryRunner(t, retryConfig(retryPolicy()), func(context.Context, contract.SubjectID, contract.ModelRequest) (contract.ModelStream, error) {
						calls++
						return stream, openErr
					})
					req := retryRequest()
					s, balance := retryRunState(t, req, 5, 8192)
					n, _ := inputSize(req, balance.ModelInput)
					r.modelReply(s, "owner", req, n, &balance, nil)
					if calls != 1 || stream.closed.Load() != 1 || (openErr != nil && reads != 0) || s.result.Answer != nil || s.result.Outcome != contract.Failed {
						t.Fatalf("calls=%d reads=%d closed=%d result=%+v", calls, reads, stream.closed.Load(), s.result)
					}
				})
			}
		}
	}
}

func TestModelRetryCancellationAndDeadline(t *testing.T) {
	for _, phase := range []string{"backoff", "open"} {
		for _, stop := range []string{"cancel", "deadline"} {
			t.Run(phase+"/"+stop, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					p := retryPolicy()
					p.InitialBackoff, p.MaxBackoff = time.Minute, time.Minute
					cfg := retryConfig(p)
					cfg.DefaultBudget.Timeout, cfg.BudgetCaps.Timeout = ptr(time.Second), ptr(time.Second)
					calls := 0
					called := make(chan struct{})
					r := newRetryRunner(t, cfg, func(ctx context.Context, _ contract.SubjectID, _ contract.ModelRequest) (contract.ModelStream, error) {
						calls++
						close(called)
						if phase == "open" {
							<-ctx.Done()
						}
						return nil, contract.ErrModelRateLimited
					})
					started := time.Now()
					if _, err := r.Start(context.Background(), "owner", contract.StartRequest{ID: "run", Model: "chat"}); err != nil {
						t.Fatal(err)
					}
					<-called
					synctest.Wait()
					want, code, elapsed := contract.TimedOut, contract.StopDeadline, time.Second
					if stop == "cancel" {
						if err := r.Cancel(context.Background(), "owner", "run"); err != nil {
							t.Fatal(err)
						}
						want, code, elapsed = contract.Cancelled, contract.StopCancelled, 0
					}
					result, err := r.Wait(context.Background(), "owner", "run")
					synctest.Wait()
					if err != nil || result.Outcome != want || result.Stop.Code != code || calls != 1 || time.Since(started) != elapsed {
						t.Fatalf("result=%+v err=%v calls=%d elapsed=%v", result, err, calls, time.Since(started))
					}
				})
			})
		}
	}
}

func TestModelRetrySummaryInputBudget(t *testing.T) {
	for _, succeeds := range []bool{false, true} {
		t.Run(fmt.Sprint(succeeds), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				req := retryRequest()
				req.Context = &contract.ModelContextOptions{MaxOutputTokens: 16}
				n, _ := inputSize(req, 8192)
				s, balance := retryRunState(t, req, 5, 2*n)
				calls := 0
				r := newRetryRunner(t, retryConfig(retryPolicy()), func(context.Context, contract.SubjectID, contract.ModelRequest) (contract.ModelStream, error) {
					calls++
					if !succeeds || calls == 1 {
						return nil, contract.ErrModelOverloaded
					}
					return &retryStream{recv: func() (contract.ModelEvent, error) {
						return contract.ModelEvent{Kind: contract.ModelCompleted, Reply: &contract.ModelReply{
							Finish: contract.ModelFinishStop, Text: "[]", Usage: &contract.Usage{InputTokens: 3, OutputTokens: 1},
						}}, nil
					}}, nil
				})
				r.generateSummary(s, "owner", checkedView{req: req, bytes: n}, contract.ModelContextPolicy{}, &balance)
				output := uint64(1024)
				if succeeds {
					output -= 2
					if s.usage == nil || s.usage.InputTokens != 3 || s.usage.OutputTokens != 1 {
						t.Fatalf("summary usage=%+v", s.usage)
					}
				}
				if calls != 2 || balance.ModelRequests != 3 || balance.ModelInput != 0 || balance.Output != output {
					t.Fatalf("summary calls=%d balance=%+v", calls, balance)
				}
			})
		})
	}
}

func BenchmarkModelOpen(b *testing.B) {
	for _, enabled := range []bool{false, true} {
		b.Run(fmt.Sprintf("retry=%v", enabled), func(b *testing.B) {
			req := retryRequest()
			budget := limits{Timeout: time.Hour, ModelRequests: 5, ModelInput: 8192, Output: 1024}
			s := newState(contract.StartRequest{ID: req.RunID}, budget, time.Now().Add(time.Hour), 4096)
			defer s.cancel()
			stream := retryCompletion()
			r := &Runner{open: func(context.Context, contract.SubjectID, contract.ModelRequest) (contract.ModelStream, error) {
				return stream, nil
			}}
			if enabled {
				r.modelRetry = *retryPolicy()
			}
			n, _ := inputSize(req, budget.ModelInput)
			b.ReportAllocs()
			for b.Loop() {
				balance := budget
				got, err := r.openModel(s, "owner", req, n, &balance, false)
				if err != nil || got == nil {
					b.Fatal(err)
				}
				_ = got.Close()
			}
		})
	}
}
