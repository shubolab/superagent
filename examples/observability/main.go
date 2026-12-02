// An offline host with metadata-only slog lifecycle hooks.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	agent "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/examples/internal/demo"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := run(demo.WithCaller(ctx, demo.Subject), logger); err != nil {
		logger.Error("example failed") // Do not log arbitrary provider error text.
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	model := demo.ModelFunc(func(ctx context.Context, _ agent.ModelRequest) (agent.ModelStream, error) {
		return demo.Reply(ctx, agent.ModelReply{Finish: agent.ModelFinishStop, Text: "offline answer",
			Usage: &agent.Usage{InputTokens: 7, OutputTokens: 2}}), nil
	})
	cfg := demo.Config(model)
	runner := cfg.LocalRunners["local"]
	logRun := slogRunHook(logger)
	finished := make(chan struct{})
	runner.RunHook = func(event agent.RunMetadata) {
		logRun(event)
		if event.Phase == agent.RunFinished {
			close(finished)
		}
	}
	runner.RunHookBuffer = 64
	cfg.LocalRunners["local"] = runner
	client, err := demo.Client(cfg)
	if err != nil {
		return err
	}
	run, err := client.Start(ctx, agent.StartRequest{ID: "observability-demo", Model: "offline",
		Input: agent.UserMessage{Text: "This message is not logged."}})
	if err != nil {
		return err
	}
	result, err := run.Wait(ctx)
	if err != nil {
		return err
	}
	if result.Outcome != agent.Succeeded {
		return fmt.Errorf("unexpected outcome: %s", result.Outcome)
	}
	// Wait is independent of hook delivery. This single-Run demo explicitly waits
	// for its logger before exiting; production hosts own their exporter shutdown.
	select {
	case <-finished:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Replace this callback with a host trace/metrics adapter using the same metadata.
// Logger handlers must return promptly. Use host-owned bounded export buffering.
func slogRunHook(logger *slog.Logger) agent.RunHook {
	return func(event agent.RunMetadata) {
		attrs := []slog.Attr{
			slog.String("runner", string(event.Runner)), slog.String("subject", string(event.Subject)),
			slog.String("run_id", string(event.RunID)), slog.String("model", string(event.Model)),
			slog.String("origin", string(event.Origin)), slog.String("phase", string(event.Phase)),
			slog.Time("at", event.At), slog.Duration("elapsed", event.Elapsed),
			slog.Uint64("step", uint64(event.Step)), slog.Uint64("dropped", event.Dropped),
		}
		if event.Phase != agent.RunActivated {
			attrs = append(attrs, slog.String("outcome", string(event.Outcome)), slog.String("stop", string(event.Stop)),
				slog.String("failure", string(event.Failure)), slog.String("cleanup", string(event.Cleanup)))
		}
		if event.Usage != nil {
			attrs = append(attrs, slog.Uint64("input_tokens", event.Usage.InputTokens), slog.Uint64("output_tokens", event.Usage.OutputTokens))
		}
		logger.LogAttrs(context.Background(), slog.LevelInfo, "run.lifecycle", attrs...)
	}
}
