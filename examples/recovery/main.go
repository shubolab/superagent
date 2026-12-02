package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	agent "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/examples/internal/demo"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	err := run(demo.WithCaller(ctx, demo.Subject), os.Args[1:])
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 3 && args[0] == "source" {
		return source(ctx, args[1], args[2])
	}
	if len(args) == 4 && args[0] == "restore" {
		return restore(ctx, args[1], args[2], agent.RunID(args[3]))
	}
	if len(args) != 0 {
		return errors.New("run without arguments; child phases are started automatically")
	}
	root, err := os.MkdirTemp("", "superagent-recovery-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	for _, scenario := range []string{"terminal", "interrupted"} {
		directory := filepath.Join(root, scenario)
		id, err := runSource(ctx, executable, scenario, directory)
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, executable, "restore", scenario, directory, string(id))
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("restore %s: %w", scenario, err)
		}
	}
	return nil
}

// Each phase runs in a fresh OS process. The interrupted source is killed only
// after Generate starts, so the runner has already saved its model intent.
func runSource(ctx context.Context, executable, scenario, directory string) (agent.RunID, error) {
	cmd := exec.CommandContext(ctx, executable, "source", scenario, directory)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() {
		waitErr := cmd.Wait()
		return "", fmt.Errorf("source %s missed checkpoint barrier: scanner=%v exit=%v", scenario, scanner.Err(), waitErr)
	}
	id, ready := strings.CutPrefix(scanner.Text(), "READY ")
	if !ready || id == "" {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", fmt.Errorf("unexpected source output: %q", scanner.Text())
	}
	if scenario == "interrupted" {
		if err := cmd.Process.Kill(); err != nil {
			_ = cmd.Wait()
			return "", err
		}
	}
	err = cmd.Wait() // Wait for process exit and OS lock release before restoring.
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if scenario == "terminal" && err != nil {
		return "", err
	}
	if scenario == "interrupted" && err == nil {
		return "", errors.New("interrupted source unexpectedly exited normally")
	}
	fmt.Printf("%s source: pid=%d run=%s exited\n", scenario, cmd.Process.Pid, id)
	return agent.RunID(id), nil
}

func openSession(ctx context.Context, directory string, model agent.ModelProvider) (*agent.Session, error) {
	cfg := demo.Config(model)
	runner := cfg.LocalRunners["local"]
	runner.Recovery = &agent.RecoveryConfig{
		Directory: filepath.Join(directory, "runs"), BindingVersion: "offline-recovery-v1",
		ReconcileTimeout: time.Second,
	}
	cfg.LocalRunners["local"] = runner
	client, err := demo.Client(cfg)
	if err != nil {
		return nil, err
	}
	return client.OpenSession(ctx, "conversation", agent.SessionConfig{
		Directory: filepath.Join(directory, "sessions"), MaxTurns: 4, MaxHistoryBytes: 16 << 10,
	})
}

func source(ctx context.Context, scenario, directory string) error {
	model := demo.ModelFunc(func(ctx context.Context, req agent.ModelRequest) (agent.ModelStream, error) {
		if scenario == "interrupted" {
			fmt.Println("READY", req.RunID)
			<-ctx.Done() // The parent kills this process while the model is in flight.
			return nil, ctx.Err()
		}
		return demo.Reply(ctx, agent.ModelReply{Finish: agent.ModelFinishStop, Text: "saved before restart"}), nil
	})
	session, err := openSession(ctx, directory, model)
	if err != nil {
		return err
	}
	id := session.NewRunID()
	run, err := session.Start(ctx, agent.StartRequest{
		ID: id, Model: "offline", Input: agent.UserMessage{Text: "Remember this turn."},
	}) // Session.Start owns Recoverable and the committed history snapshot.
	if err != nil {
		return err
	}
	result, err := run.Wait(ctx)
	if err != nil {
		return err
	}
	if result.Outcome != agent.Succeeded {
		return fmt.Errorf("source result: %+v", result)
	}
	fmt.Println("READY", id)
	return nil // Exit after the terminal checkpoint, before committing session history.
}

func restore(ctx context.Context, scenario, directory string, original agent.RunID) error {
	var modelCalls atomic.Uint64
	model := demo.ModelFunc(func(ctx context.Context, _ agent.ModelRequest) (agent.ModelStream, error) {
		modelCalls.Add(1)
		return demo.Reply(ctx, agent.ModelReply{Finish: agent.ModelFinishStop, Text: "saved before restart"}), nil
	})
	session, err := openSession(ctx, directory, model)
	if err != nil {
		return err
	}
	pending, err := session.InspectPending(ctx)
	if err != nil {
		return err
	}
	if pending.RunID != original {
		return fmt.Errorf("original RunID changed: %q != %q", pending.RunID, original)
	}
	wantOutcome := agent.Succeeded
	var receipt agent.SessionCommit
	if scenario == "terminal" {
		if pending.State != agent.RecoverySave {
			return fmt.Errorf("expected retained terminal result: %+v", pending)
		}
		receipt, err = session.CommitPendingResult(ctx, original) // Reads trusted evidence; never starts a Run.
	} else {
		if pending.State != agent.RecoveryContinue {
			return fmt.Errorf("expected original checkpoint: %+v", pending)
		}
		run, recoverErr := session.Recover(ctx, original)
		if recoverErr != nil {
			return recoverErr
		}
		result, waitErr := run.Wait(ctx)
		if waitErr != nil {
			return waitErr
		}
		if run.ID() != original || result.Outcome != agent.Failed || result.Stop == nil || result.Stop.Code != agent.StopModelInterrupted {
			return fmt.Errorf("expected safe model interruption: %+v", result)
		}
		fmt.Printf("interrupted stop=%s\n", result.Stop.Code)
		wantOutcome = agent.Failed
		receipt, err = session.CommitRun(ctx, original)
	}
	if err != nil {
		return err
	}
	turn, err := session.ReadTurn(ctx, receipt.Version)
	if err != nil {
		return err
	}
	if receipt.RunID != original || receipt.Version != 1 || turn.Commit != receipt || turn.Outcome != wantOutcome || modelCalls.Load() != 0 {
		return fmt.Errorf("unexpected restored turn: %+v; model_calls=%d", turn, modelCalls.Load())
	}
	if scenario == "terminal" && (len(turn.Messages) != 2 || turn.Messages[1].Assistant == nil || turn.Messages[1].Assistant.Text != "saved before restart") {
		return fmt.Errorf("terminal answer changed: %+v", turn)
	}
	fmt.Printf("%s restore: pid=%d run=%s pending=%s outcome=%s version=%d model_calls=0\n",
		scenario, os.Getpid(), original, pending.State, turn.Outcome, receipt.Version)
	return nil
}
