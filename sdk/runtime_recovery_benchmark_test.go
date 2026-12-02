//go:build darwin || linux

package sdk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/shubolab/superagent/internal/contract"
)

const reliabilityBenchmarkRoot = "SUPERAGENT_RELIABILITY_BENCHMARK_ROOT"

type recoveryBenchmarkProof struct {
	PID     int
	Result  contract.Result
	Receipt SessionCommit
}

// Runs in a new test-binary process, including when the parent is a benchmark.
// The source process uses the existing Stage C fault/barrier harness.
func TestReliabilityRecoveryBenchmarkProcess(t *testing.T) {
	root := os.Getenv(reliabilityBenchmarkRoot)
	if root == "" {
		return
	}
	id := contract.RunID(os.Getenv("SUPERAGENT_RELIABILITY_BENCHMARK_ID"))
	ctx := sessionTestContext(t)
	var client *Client
	name := SessionID("conversation")
	if os.Getenv("SUPERAGENT_RELIABILITY_BENCHMARK_CASE") == "receipt" {
		client, _ = fixtureClient(t, defaultRecoveryFixture(root))
		name = "tool"
	} else {
		client = plainSessionClient(t, root, "v1", time.Minute)
	}
	s := openTestSession(t, ctx, client, root, name)
	if pending, err := s.PendingRun(ctx); err != nil || pending != id || id == "" {
		t.Fatalf("original pending Run = %q, expected %q: %v", pending, id, err)
	}
	run, err := s.Recover(ctx, id)
	if err != nil || run.ID() != id {
		t.Fatalf("recover original: %v, %v", run, err)
	}
	result := waitSessionRun(t, ctx, run, contract.Succeeded)
	if result.RunID != id {
		t.Fatalf("terminal RunID = %q, expected %q", result.RunID, id)
	}
	receipt := commitSessionRun(t, ctx, s, id, 1)
	again := commitSessionRun(t, ctx, s, id, 1)
	turn, err := s.ReadTurn(ctx, 1)
	if err != nil || receipt != again || turn.Commit != receipt || turn.Outcome != result.Outcome || !reflect.DeepEqual(turn.Messages, result.Messages) {
		t.Fatalf("durable terminal delta changed: %+v / %+v: %v", receipt, turn, err)
	}
	if pending, err := s.PendingRun(ctx); err != nil || pending != "" {
		t.Fatalf("pending after commit %q: %v", pending, err)
	}
	sessionLog(t, root, "benchmark-proof", recoveryBenchmarkProof{os.Getpid(), result, receipt})
}

func benchmarkRecoveryLog[T any](tb testing.TB, root, name string) []T {
	tb.Helper()
	f, err := os.Open(filepath.Join(root, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()
	var values []T
	decoder := json.NewDecoder(f)
	for {
		var value T
		err := decoder.Decode(&value)
		if err == io.EOF {
			return values
		}
		if err != nil {
			tb.Fatal(err)
		}
		values = append(values, value)
	}
}

// Preparation is excluded from benchmark time. Kill only after the harness has
// returned from the real durable receipt journal, before runner settlement.
func prepareRecoveryBenchmark(tb testing.TB, root, scenario string) (contract.RunID, int) {
	tb.Helper()
	if err := os.MkdirAll(filepath.Join(root, "workspace", "other"), 0700); err != nil {
		tb.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(tb.Context(), 15*time.Second)
	defer cancel()
	action := "unsealed"
	if scenario == "receipt" {
		action = "tool-crash"
	}
	cmd := sessionProcessCommand(ctx, root, action)
	var output, stderr strings.Builder
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		tb.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		tb.Fatal(err)
	}
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	scanner := bufio.NewScanner(pipe)
	hit := false
	for scanner.Scan() {
		if scenario == "receipt" && scanner.Text() == "READY after-receipt" {
			hit = true
			break
		}
		output.WriteString(scanner.Text() + "\n")
	}
	if scenario == "receipt" {
		if !hit {
			err := cmd.Wait()
			waited = true
			tb.Fatalf("receipt barrier missing: %v / %v\n%s%s", scanner.Err(), err, output.String(), stderr.String())
		}
		if err := cmd.Process.Kill(); err != nil {
			tb.Fatal(err)
		}
		err := cmd.Wait()
		waited = true
		if err == nil {
			tb.Fatal("source should have been killed")
		}
		keys := benchmarkRecoveryLog[contract.ReceiptKey](tb, root, "invoked")
		models := benchmarkRecoveryLog[contract.ModelRequest](tb, root, "models")
		if len(keys) != 1 || len(models) != 1 || models[0].Step != 1 || models[0].RunID != keys[0].RunID {
			tb.Fatalf("invalid source: keys=%+v models=%+v", keys, models)
		}
		return keys[0].RunID, cmd.Process.Pid
	}
	err = cmd.Wait()
	waited = true
	if err != nil {
		tb.Fatalf("terminal source: %v\n%s%s", err, output.String(), stderr.String())
	}
	ids := benchmarkRecoveryLog[contract.RunID](tb, root, "session-ids")
	models := benchmarkRecoveryLog[contract.ModelRequest](tb, root, "session-models")
	if len(ids) != 1 || len(models) != 1 || ids[0] != models[0].RunID {
		tb.Fatalf("invalid terminal source: ids=%v models=%+v", ids, models)
	}
	return ids[0], cmd.Process.Pid
}

func runRecoveryBenchmark(tb testing.TB, root, scenario string, id contract.RunID) {
	tb.Helper()
	ctx, cancel := context.WithTimeout(tb.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestReliabilityRecoveryBenchmarkProcess$")
	cmd.Env = append(os.Environ(), reliabilityBenchmarkRoot+"="+root,
		"SUPERAGENT_RELIABILITY_BENCHMARK_CASE="+scenario, "SUPERAGENT_RELIABILITY_BENCHMARK_ID="+string(id))
	if out, err := cmd.CombinedOutput(); err != nil {
		tb.Fatalf("recovery child: %v\n%s", err, out)
	}
}

func verifyRecoveryBenchmark(tb testing.TB, root, scenario string, id contract.RunID, sourcePID int) {
	tb.Helper()
	proof := benchmarkRecoveryLog[recoveryBenchmarkProof](tb, root, "benchmark-proof")
	if len(proof) != 1 || proof[0].PID == sourcePID || proof[0].PID == os.Getpid() || proof[0].Result.RunID != id || proof[0].Receipt.RunID != id || proof[0].Receipt.Version != 1 || proof[0].Receipt.Digest == "" {
		tb.Fatalf("invalid cross-process terminal proof: %+v (source pid=%d)", proof, sourcePID)
	}
	if scenario == "receipt" {
		models := benchmarkRecoveryLog[contract.ModelRequest](tb, root, "models")
		invoked := benchmarkRecoveryLog[contract.ReceiptKey](tb, root, "invoked")
		queries := benchmarkRecoveryLog[contract.ReceiptKey](tb, root, "queries")
		effect, err := os.ReadFile(filepath.Join(root, "workspace", "notes.txt"))
		if err != nil || string(effect) != "saved:c1\n" || len(invoked) != 1 || len(queries) != 1 || invoked[0] != queries[0] || len(models) != 2 || models[0].RunID != id || models[1].RunID != id || models[0].Step != 1 || models[1].Step != 2 {
			tb.Fatalf("repeated model/effect or lost reconciliation: models=%+v invoked=%+v queries=%+v effect=%q (%v)", models, invoked, queries, effect, err)
		}
		result := proof[0].Result
		if len(result.Messages) != 4 || result.Messages[2].Tool == nil || result.Messages[2].Tool.Result.RunID != id || result.Messages[2].Tool.Result.CallID != "c1" || result.Messages[2].Tool.Result.State != contract.ToolExecutionKnown || result.Answer == nil || result.Answer.Text != "done" {
			tb.Fatalf("confirmed tool result was not preserved: %+v", result)
		}
	} else {
		models := benchmarkRecoveryLog[contract.ModelRequest](tb, root, "session-models")
		if len(models) != 1 || models[0].RunID != id || len(benchmarkRecoveryLog[contract.ReceiptKey](tb, root, "invoked")) != 0 {
			tb.Fatalf("terminal recovery dispatched work: %+v", models)
		}
		result := proof[0].Result
		if len(result.Messages) != 2 || result.Messages[0].User == nil || result.Messages[0].User.Text != "first" || result.Answer == nil || result.Answer.Text != "reply first" {
			tb.Fatalf("original terminal result changed: %+v", result)
		}
	}
}

func TestReliabilityRecoveryBenchmarkFixtures(t *testing.T) {
	for _, scenario := range []string{"receipt", "terminal"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			id, pid := prepareRecoveryBenchmark(t, root, scenario)
			runRecoveryBenchmark(t, root, scenario, id)
			verifyRecoveryBenchmark(t, root, scenario, id, pid)
		})
	}
}

// ns/op includes new process startup, assembly, actual recovery, Wait, durable
// session commit, API assertions, proof Sync and child exit. Parent allocations
// reported by -benchmem exclude allocations made by the child process.
func BenchmarkSessionProcessRecovery(b *testing.B) {
	for _, scenario := range []string{"receipt", "terminal"} {
		b.Run(scenario, func(b *testing.B) {
			b.StopTimer()
			base := b.TempDir()
			for range b.N {
				root, err := os.MkdirTemp(base, "iteration-")
				if err != nil {
					b.Fatal(err)
				}
				id, pid := prepareRecoveryBenchmark(b, root, scenario)
				b.StartTimer()
				runRecoveryBenchmark(b, root, scenario, id)
				b.StopTimer()
				verifyRecoveryBenchmark(b, root, scenario, id, pid)
				if err := os.RemoveAll(root); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
