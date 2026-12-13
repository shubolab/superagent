package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/shubolab/superagent/internal/contract"
	"github.com/shubolab/superagent/internal/durable"
	api "github.com/shubolab/superagent/session"
)

const readContractChildRoot = "SUPERAGENT_SESSION_READ_CONTRACT_ROOT"

func readContractContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func readContractStore(t *testing.T, ctx context.Context, root string) *Store {
	t.Helper()
	if !durable.Supported {
		t.Skip("local session storage requires process locks")
	}
	s, err := Open(ctx, Config{Directory: root, MaxTurns: 8, MaxHistoryBytes: 16 << 10},
		Scope{Subject: "owner", Session: "read-contract", Runner: "local"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func readContractCommit(t *testing.T, ctx context.Context, s *Store, input string) api.Turn {
	t.Helper()
	b := Backend{s}
	state, err := b.LoadState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := s.NewRunID()
	messages := []contract.Message{{User: &contract.UserMessage{Text: input}},
		{Assistant: &contract.AssistantMessage{Text: "reply " + input}}}
	digest, err := api.ResultDigest(contract.Succeeded, messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	pending := Pending{Version: state.Version, FirstVersion: state.Version + 1,
		Binding: strings.Repeat("b", 64), RequestDigest: digest,
		Request: contract.StartRequest{ID: id, Recoverable: true, Input: *messages[0].User}}
	if err := b.Reserve(ctx, pending); err != nil {
		t.Fatal(err)
	}
	turn := api.Turn{Receipt: api.Receipt{RunID: id, Version: state.Version + 1, Digest: digest},
		RequestDigest: digest, Outcome: contract.Succeeded, Messages: messages}
	if err := b.Seal(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if receipt, err := b.Publish(ctx, id, digest); err != nil || receipt != turn.Receipt {
		t.Fatalf("publish: %+v, %v", receipt, err)
	}
	return turn
}

func TestSessionReadContractWriterProcess(t *testing.T) {
	root := os.Getenv(readContractChildRoot)
	if root == "" {
		return
	}
	ctx := readContractContext(t)
	s := readContractStore(t, ctx, root)
	if turn := readContractCommit(t, ctx, s, "second"); turn.Version != 2 {
		t.Fatalf("child committed version %d, want 2", turn.Version)
	}
}

func TestSessionReadsObserveAnotherProcessCommit(t *testing.T) {
	ctx := readContractContext(t)
	root := t.TempDir()
	s := readContractStore(t, ctx, root)
	b := Backend{s}
	first := readContractCommit(t, ctx, s, "first")
	// Warm every read path before another process atomically replaces the index.
	if state, err := b.LoadState(ctx); err != nil || state.Version != 1 {
		t.Fatalf("initial state: %+v, %v", state, err)
	}
	if _, err := b.ReadTurn(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.ReadWindow(ctx, 1, 1, 16<<10, true); err != nil {
		t.Fatal(err)
	}
	if _, err := b.LookupCommit(ctx, first.RunID); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSessionReadContractWriterProcess$")
	cmd.Env = append(os.Environ(), readContractChildRoot+"="+root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("writer process: %v\n%s", err, out)
	}
	if cmd.ProcessState.Pid() == os.Getpid() {
		t.Fatal("writer did not run in another process")
	}
	state, err := b.LoadState(ctx)
	if err != nil || state.Version != 2 || state.Pending != nil {
		t.Fatalf("long-lived reader missed commit: %+v, %v", state, err)
	}
	second, err := b.ReadTurn(ctx, 2)
	if err != nil || second.Version != 2 || len(second.Messages) != 2 || second.Messages[0].User == nil || second.Messages[1].Assistant == nil ||
		second.Messages[0].User.Text != "second" || second.Messages[1].Assistant.Text != "reply second" {
		t.Fatalf("new turn: %+v, %v", second, err)
	}
	windowFirst, window, err := b.ReadWindow(ctx, 2, 1, 16<<10, true)
	if err != nil || windowFirst != 1 || !reflect.DeepEqual(window, append(first.Messages, second.Messages...)) {
		t.Fatalf("new window: first=%d messages=%+v error=%v", windowFirst, window, err)
	}
	if record, err := b.LookupCommit(ctx, second.RunID); err != nil || record.Receipt == nil || *record.Receipt != second.Receipt || record.Sealed != nil {
		t.Fatalf("new receipt: %+v, %v", record, err)
	}
}

func TestSessionReadResultsAreIndependent(t *testing.T) {
	ctx := readContractContext(t)
	s := readContractStore(t, ctx, t.TempDir())
	b := Backend{s}
	committed := readContractCommit(t, ctx, s, "first")
	turn, err := b.ReadTurn(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, window, err := b.ReadWindow(ctx, 1, 1, 16<<10, true)
	if err != nil {
		t.Fatal(err)
	}
	turn.Messages[0].User.Text = "changed turn"
	window[1].Assistant.Text = "changed window"
	if again, err := b.ReadTurn(ctx, 1); err != nil || !reflect.DeepEqual(again, committed) || window[0].User.Text != "first" || turn.Messages[1].Assistant.Text != "reply first" {
		t.Fatalf("turn/window snapshots shared mutable data: %+v, %v", again, err)
	}
	left, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	right, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	left.Receipts[0].Digest = "changed"
	left.HistoryEnds[0] = -1
	if right.Receipts[0].Digest != committed.Digest || right.HistoryEnds[0] <= 0 {
		t.Fatal("index snapshots shared slice storage")
	}
	requests := uint64(2)
	pending := Pending{Version: 1, FirstVersion: 2, Binding: strings.Repeat("b", 64), RequestDigest: strings.Repeat("a", 64),
		Request: contract.StartRequest{ID: s.NewRunID(), Recoverable: true, Input: contract.UserMessage{Text: "pending"},
			Tools: []contract.ToolRef{"probe"}, Budget: contract.Budget{MaxModelRequests: &requests}}}
	encoded, err := json.Marshal(pending)
	if err != nil {
		t.Fatal(err)
	}
	var expected Pending
	if err := json.Unmarshal(encoded, &expected); err != nil {
		t.Fatal(err)
	}
	if err := b.Reserve(ctx, pending); err != nil {
		t.Fatal(err)
	}
	stateA, err := b.LoadState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stateB, err := b.LoadState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stateA.Pending, &expected) || !reflect.DeepEqual(stateB.Pending, &expected) {
		t.Fatalf("pending snapshot changed before mutation: A=%+v B=%+v", stateA, stateB)
	}
	stateA.Pending.Request.Input.Text = "changed pending"
	stateA.Pending.Request.Tools[0] = "changed tool"
	*stateA.Pending.Request.Budget.MaxModelRequests = 999
	if stateC, err := b.LoadState(ctx); err != nil || !reflect.DeepEqual(stateB.Pending, &expected) || !reflect.DeepEqual(stateC.Pending, &expected) {
		t.Fatalf("pending snapshots shared nested data or changed disk: B=%+v C=%+v, %v", stateB, stateC, err)
	}
}

func TestSessionWarmReadsRejectReplacedCorruptIndex(t *testing.T) {
	ctx := readContractContext(t)
	s := readContractStore(t, ctx, t.TempDir())
	b := Backend{s}
	readContractCommit(t, ctx, s, "first")
	readContractCommit(t, ctx, s, "second")
	valid, err := os.ReadFile(s.indexPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func([]byte) []byte
		want   error
	}{
		{"unknown-field", func(data []byte) []byte { return append(data[:len(data)-1], []byte(`,"Unexpected":true}`)...) }, ErrStorage},
		{"nested-unknown-field", func(data []byte) []byte {
			return bytes.Replace(data, []byte(`"Receipts":[{`), []byte(`"Receipts":[{"Unexpected":true,`), 1)
		}, ErrStorage},
		{"extra-json-value", func(data []byte) []byte { return append(data, []byte("\n{}")...) }, ErrStorage},
		{"duplicate-receipt", func(data []byte) []byte {
			var idx Index
			if err := json.Unmarshal(data, &idx); err != nil {
				t.Fatal(err)
			}
			idx.Receipts[1].RunID = idx.Receipts[0].RunID
			data, err := json.Marshal(idx)
			if err != nil {
				t.Fatal(err)
			}
			return data
		}, ErrStorage},
		{"history-offset", func(data []byte) []byte {
			var idx Index
			if err := json.Unmarshal(data, &idx); err != nil {
				t.Fatal(err)
			}
			idx.HistoryEnds[1] = idx.HistoryEnds[0]
			data, err := json.Marshal(idx)
			if err != nil {
				t.Fatal(err)
			}
			return data
		}, ErrStorage},
		{"different-owner", func(data []byte) []byte {
			return bytes.Replace(data, []byte(`"Subject":"owner"`), []byte(`"Subject":"other"`), 1)
		}, ErrOwnership},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := b.LoadState(ctx); err != nil {
				t.Fatal(err)
			}
			damaged := tc.change(bytes.Clone(valid))
			if bytes.Equal(valid, damaged) {
				t.Fatal("corruption fixture did not change the index")
			}
			t.Cleanup(func() {
				if _, err := durable.WriteBytes(s.indexPath, valid); err != nil {
					t.Fatal(err)
				}
			})
			if _, err := durable.WriteBytes(s.indexPath, damaged); err != nil {
				t.Fatal(err)
			}
			if _, err := b.LoadState(ctx); !errors.Is(err, tc.want) {
				t.Fatalf("state accepted replaced index: %v", err)
			}
			if _, err := b.ReadTurn(ctx, 1); !errors.Is(err, tc.want) {
				t.Fatalf("turn accepted replaced index: %v", err)
			}
			if _, _, err := b.ReadWindow(ctx, 2, 1, 16<<10, true); !errors.Is(err, tc.want) {
				t.Fatalf("window accepted replaced index: %v", err)
			}
		})
	}
}

func TestSessionWarmReadsRejectChangedHistory(t *testing.T) {
	ctx := readContractContext(t)
	s := readContractStore(t, ctx, t.TempDir())
	b := Backend{s}
	readContractCommit(t, ctx, s, "first")
	valid, err := os.ReadFile(s.historyPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"digest-mismatch", bytes.Replace(valid, []byte("reply first"), []byte("reply other"), 1)},
		{"truncated-record", valid[:len(valid)-1]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := b.ReadTurn(ctx, 1); err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(valid, tc.data) {
				t.Fatal("corruption fixture did not change history")
			}
			t.Cleanup(func() {
				if _, err := durable.WriteBytes(s.historyPath(), valid); err != nil {
					t.Fatal(err)
				}
			})
			if _, err := durable.WriteBytes(s.historyPath(), tc.data); err != nil {
				t.Fatal(err)
			}
			if _, err := b.ReadTurn(ctx, 1); !errors.Is(err, ErrStorage) {
				t.Fatalf("turn accepted changed history: %v", err)
			}
			if _, _, err := b.ReadWindow(ctx, 1, 1, 16<<10, true); !errors.Is(err, ErrStorage) {
				t.Fatalf("window accepted changed history: %v", err)
			}
		})
	}
}

func TestSessionStopDetailIntegrity(t *testing.T) {
	ctx := readContractContext(t)
	s := readContractStore(t, ctx, t.TempDir())
	b := Backend{s}
	id := s.NewRunID()
	input := contract.UserMessage{Text: "hello"}
	requestDigest := strings.Repeat("a", 64)
	pending := Pending{FirstVersion: 1, Binding: requestDigest, RequestDigest: requestDigest,
		Request: contract.StartRequest{ID: id, Recoverable: true, Input: input}}
	if err := b.Reserve(ctx, pending); err != nil {
		t.Fatal(err)
	}
	turn := api.Turn{
		Receipt: api.Receipt{RunID: id, Version: 1}, RequestDigest: requestDigest,
		Outcome: contract.BudgetExceeded, Messages: []contract.Message{{User: &input}},
		Stop: &contract.StopDetail{Code: contract.StopContextWindowLimit, Step: 1, LimitTokens: 1234},
	}
	digest, err := api.ResultDigest(turn.Outcome, turn.Messages, turn.Stop)
	if err != nil {
		t.Fatal(err)
	}
	turn.Digest = digest
	if err := b.Seal(ctx, turn); err != nil {
		t.Fatal(err)
	}
	record, err := b.LookupCommit(ctx, id)
	if err != nil || record.Sealed == nil || !reflect.DeepEqual(*record.Sealed, turn) {
		t.Fatalf("sealed turn = %+v, %v", record.Sealed, err)
	}
	record.Sealed.Stop.LimitTokens++
	if err := b.Seal(ctx, *record.Sealed); !errors.Is(err, ErrContent) {
		t.Fatalf("changed stop accepted before publish: %v", err)
	}
	if receipt, err := b.Publish(ctx, id, digest); err != nil || receipt != turn.Receipt {
		t.Fatalf("publish = %+v, %v", receipt, err)
	}
	if err := b.Seal(ctx, *record.Sealed); !errors.Is(err, ErrContent) {
		t.Fatalf("changed stop accepted after publish: %v", err)
	}
	raw, err := os.ReadFile(s.historyPath())
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(raw, []byte(`"LimitTokens":1234`), []byte(`"LimitTokens":1235`), 1)
	if bytes.Equal(raw, changed) {
		t.Fatal("stop detail missing from committed history")
	}
	if _, err := durable.WriteBytes(s.historyPath(), changed); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ReadTurn(ctx, 1); !errors.Is(err, ErrStorage) {
		t.Fatalf("tampered stop accepted: %v", err)
	}
}
