package main

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	agent "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/examples/internal/demo"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx = demo.WithCaller(ctx, demo.Subject)
	for _, scenario := range []struct {
		name     string
		requests uint64
		outcome  agent.RunOutcome
	}{
		{"retry", 2, agent.Succeeded},
		{"budget", 1, agent.BudgetExceeded},
	} {
		var calls atomic.Uint64
		model := demo.ModelFunc(func(ctx context.Context, _ agent.ModelRequest) (agent.ModelStream, error) {
			if calls.Add(1) == 1 {
				// A definite rejection before any stream exists. Arbitrary network
				// errors and failures while reading a stream are not retryable.
				return nil, agent.ErrModelRateLimited
			}
			return demo.Reply(ctx, agent.ModelReply{Finish: agent.ModelFinishStop, Text: "ready"}), nil
		})
		cfg := demo.Config(model)
		runner := cfg.LocalRunners["local"]
		runner.ModelRetry = &agent.ModelRetryPolicy{
			MaxAttempts: 3, InitialBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond,
		}
		runner.DefaultBudget.MaxModelRequests = demo.Ptr(scenario.requests)
		runner.BudgetCaps = runner.DefaultBudget
		cfg.LocalRunners["local"] = runner
		client, err := demo.Client(cfg)
		if err != nil {
			return err
		}
		run, err := client.Start(ctx, agent.StartRequest{
			ID: agent.RunID(scenario.name), Model: "offline", Input: agent.UserMessage{Text: "Ready?"},
		})
		if err != nil {
			return err
		}
		result, err := run.Wait(ctx)
		if err != nil {
			return err
		}
		if result.Outcome != scenario.outcome || calls.Load() != scenario.requests {
			return fmt.Errorf("%s: outcome=%s calls=%d", scenario.name, result.Outcome, calls.Load())
		}
		if scenario.name == "retry" {
			if result.Answer == nil || result.Answer.Text != "ready" {
				return fmt.Errorf("unexpected answer: %+v", result.Answer)
			}
			fmt.Printf("retry: %s calls=%d answer=%q\n", result.Outcome, calls.Load(), result.Answer.Text)
		} else {
			if result.Stop == nil || result.Stop.Code != agent.StopModelRequestLimit {
				return fmt.Errorf("unexpected budget stop: %+v", result.Stop)
			}
			fmt.Printf("budget: %s calls=%d stop=%s\n", result.Outcome, calls.Load(), result.Stop.Code)
		}
	}
	return nil
}
