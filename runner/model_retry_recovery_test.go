package runner

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shubolab/superagent/internal/contract"
	"github.com/shubolab/superagent/internal/durable"
	"github.com/shubolab/superagent/mesh"
)

func retryRecoveryConfig(t *testing.T) contract.RunnerConfig {
	t.Helper()
	if !durable.Supported {
		t.Skip("local recovery is unavailable")
	}
	cfg := retryConfig(&contract.ModelRetryPolicy{MaxAttempts: 3, InitialBackoff: time.Nanosecond, MaxBackoff: time.Nanosecond})
	cfg.Recovery = &contract.RecoveryConfig{Directory: t.TempDir(), BindingVersion: "v1", ReconcileTimeout: time.Second,
		Takeover: &contract.TakeoverConfig{LeaseDuration: time.Minute}}
	return cfg
}

func TestModelRetryPersistsEveryIntent(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		t.Run(map[bool]string{false: "local", true: "takeover"}[takeover], func(t *testing.T) {
			cfg := retryRecoveryConfig(t)
			calls := 0
			var r *Runner
			r = newRetryRunner(t, cfg, func(ctx context.Context, subject contract.SubjectID, req contract.ModelRequest) (contract.ModelStream, error) {
				calls++
				path, identity := r.recoveryPath(subject, req.RunID)
				c, err := readCheckpoint(path, identity)
				n, _ := inputSize(req, 8192)
				if err != nil || !c.ModelInFlight || c.ModelAdmitted || c.Step != 1 || req.Step != 1 ||
					c.Balance.ModelRequests != 5-uint64(calls) || c.Balance.ModelInput != 8192-n*uint64(calls) {
					t.Errorf("attempt %d preceded intent or accounting: checkpoint=%+v err=%v", calls, c, err)
				}
				if takeover {
					s, _ := r.get(subject, req.RunID)
					l := s.checkpoint.lease
					admission := mesh.MeshRequest{Operation: mesh.Generate, Model: req,
						Environment: mesh.EnvironmentRequest{Run: contract.RunScope{Subject: subject}}}
					if err := l.Admit(ctx, admission); err != nil {
						t.Errorf("attempt %d could not acquire new admission: %v", calls, err)
						return nil, err
					}
					// Other checkpoint writes must preserve the same attempt's admission.
					s.mu.Lock()
					ok := s.saveLocked()
					s.mu.Unlock()
					if !ok {
						t.Error("save failed")
					}
					if err := l.Admit(ctx, admission); !errors.Is(err, contract.ErrAccessDenied) {
						t.Errorf("same attempt admitted twice: %v", err)
					}
				}
				if calls < 3 {
					return nil, contract.ErrModelRateLimited
				}
				return retryCompletion(), nil
			})
			req := contract.StartRequest{ID: "run", Model: "chat", Recoverable: true, Takeover: takeover, Input: contract.UserMessage{Text: "input"}}
			if _, err := r.Start(t.Context(), "owner", req); err != nil {
				t.Fatal(err)
			}
			result, err := r.Wait(t.Context(), "owner", req.ID)
			if err != nil || result.Outcome != contract.Succeeded || calls != 3 {
				t.Fatalf("result=%+v err=%v calls=%d", result, err, calls)
			}
			path, identity := r.recoveryPath("owner", req.ID)
			c, err := readCheckpoint(path, identity)
			if err != nil || c.ModelInFlight || c.ModelAdmitted || c.Balance.ModelRequests != 2 || c.Result == nil {
				t.Fatalf("final checkpoint=%+v err=%v", c, err)
			}
		})
	}
}

func TestModelRetryRecoveryNeverResendsInFlightOrBackoff(t *testing.T) {
	for _, phase := range []string{"open", "backoff"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cfg := retryRecoveryConfig(t)
				cfg.ModelRetry.InitialBackoff, cfg.ModelRetry.MaxBackoff = time.Minute, time.Minute
				called := make(chan struct{})
				oldCalls := 0
				old := newRetryRunner(t, cfg, func(ctx context.Context, _ contract.SubjectID, _ contract.ModelRequest) (contract.ModelStream, error) {
					oldCalls++
					close(called)
					if phase == "open" {
						<-ctx.Done()
					}
					return nil, contract.ErrModelOverloaded
				})
				req := contract.StartRequest{ID: "run", Model: "chat", Recoverable: true}
				if _, err := old.Start(context.Background(), "owner", req); err != nil {
					t.Fatal(err)
				}
				<-called
				synctest.Wait()
				path, identity := old.recoveryPath("owner", req.ID)
				snapshot, err := readCheckpoint(path, identity)
				if err != nil || !snapshot.ModelInFlight || snapshot.Balance.ModelRequests != 4 || snapshot.Result != nil {
					t.Fatalf("unsafe crash snapshot=%+v err=%v", snapshot, err)
				}
				if err := old.Cancel(context.Background(), "owner", req.ID); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				cfg.Recovery.Directory = t.TempDir()
				newCalls := 0
				restarted := newRetryRunner(t, cfg, func(context.Context, contract.SubjectID, contract.ModelRequest) (contract.ModelStream, error) {
					newCalls++
					return retryCompletion(), nil
				})
				newPath, _ := restarted.recoveryPath("owner", req.ID)
				if _, err := durable.Write(newPath, snapshot); err != nil {
					t.Fatal(err)
				}
				if _, err := restarted.Recover(context.Background(), "owner", req.ID); err != nil {
					t.Fatal(err)
				}
				result, err := restarted.Wait(context.Background(), "owner", req.ID)
				if err != nil || result.Outcome != contract.Failed || result.Stop.Code != contract.StopModelInterrupted || oldCalls != 1 || newCalls != 0 {
					t.Fatalf("result=%+v err=%v old=%d new=%d", result, err, oldCalls, newCalls)
				}
			})
		})
	}
}

func TestModelRetryDoesNotDispatchOnIntentFailure(t *testing.T) {
	calls := 0
	r := newRetryRunner(t, retryConfig(retryPolicy()), func(context.Context, contract.SubjectID, contract.ModelRequest) (contract.ModelStream, error) {
		calls++
		return retryCompletion(), nil
	})
	req := retryRequest()
	s, balance := retryRunState(t, req, 5, 8192)
	// A directory cannot be replaced with a checkpoint file.
	s.checkpoint = &runCheckpoint{path: t.TempDir()}
	n, _ := inputSize(req, balance.ModelInput)
	r.modelReply(s, "owner", req, n, &balance, nil)
	if calls != 0 || !errors.Is(s.checkpointErr, contract.ErrRecoveryStorage) {
		t.Fatalf("calls=%d checkpoint error=%v", calls, s.checkpointErr)
	}
}
