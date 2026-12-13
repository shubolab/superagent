package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
	"github.com/shubolab/superagent/internal/durable"
	api "github.com/shubolab/superagent/session"
)

const readBenchmarkWindow = 4096

type readBenchmarkFixture struct {
	store          *Store
	backend        Backend
	latest         Turn
	windowFirst    uint64
	windowMessages []contract.Message
}

// Seed one complete, current-format committed prefix. This deliberately avoids
// measuring Reserve/Seal/Publish or paying thousands of setup fsync calls.
func newReadBenchmarkFixture(tb testing.TB, turns int) readBenchmarkFixture {
	tb.Helper()
	if !durable.Supported {
		tb.Skip("local session storage is unavailable")
	}
	ctx := tb.Context()
	cfg := Config{Directory: tb.TempDir(), MaxTurns: uint64(turns + 1), MaxHistoryBytes: readBenchmarkWindow}
	scope := Scope{Subject: "owner", Session: "read-benchmark", Runner: "local"}
	store, err := Open(ctx, cfg, scope)
	if err != nil {
		tb.Fatal(err)
	}
	idx := Index{Format: indexFormat, Scope: scope, Version: uint64(turns)}
	var history bytes.Buffer
	var all []contract.Message
	var latest Turn
	for version := 1; version <= turns; version++ {
		messages := []contract.Message{
			{User: &contract.UserMessage{Text: fmt.Sprintf("prompt-%04d", version)}},
			{Assistant: &contract.AssistantMessage{Text: strings.Repeat("x", 512)}},
		}
		digest, err := api.ResultDigest(contract.Succeeded, messages, nil)
		if err != nil {
			tb.Fatal(err)
		}
		latest = Turn{
			Receipt: Receipt{RunID: contract.RunID(fmt.Sprintf("%s.%032x", store.namespace, version)), Version: uint64(version), Digest: digest},
			Scope:   scope, RequestDigest: strings.Repeat("a", 64), Outcome: contract.Succeeded, Messages: messages,
		}
		line, err := json.Marshal(latest)
		if err != nil {
			tb.Fatal(err)
		}
		history.Write(line)
		history.WriteByte('\n')
		idx.Receipts = append(idx.Receipts, latest.Receipt)
		idx.HistoryEnds = append(idx.HistoryEnds, int64(history.Len()))
		all = append(all, messages...)
	}
	if _, err := durable.WriteBytes(store.historyPath(), history.Bytes()); err != nil {
		tb.Fatal(err)
	}
	if err := store.Save(idx); err != nil {
		tb.Fatal(err)
	}
	store, err = Open(ctx, cfg, scope)
	if err != nil {
		tb.Fatal(err)
	}
	loaded, err := store.Load()
	if err != nil || !reflect.DeepEqual(loaded, idx) {
		tb.Fatalf("fixture index changed: %v", err)
	}
	if restored, err := store.ReadTurn(loaded, idx.Version); err != nil || !reflect.DeepEqual(restored, latest) {
		tb.Fatalf("fixture latest turn changed: %v", err)
	}
	// Compute the expected suffix directly from its encoded complete messages,
	// independently of ReadWindow's per-turn accounting.
	start := len(all) - 2
	for start >= 2 {
		encoded, err := json.Marshal(all[start-2:])
		if err != nil {
			tb.Fatal(err)
		}
		if len(encoded) > readBenchmarkWindow {
			break
		}
		start -= 2
	}
	return readBenchmarkFixture{store, Backend{store}, latest, uint64(start/2 + 1), all[start:]}
}

func TestSessionReadBenchmarkFixture(t *testing.T) {
	f := newReadBenchmarkFixture(t, 64)
	idx, err := f.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	for version := uint64(1); version <= idx.Version; version++ {
		turn, err := f.store.ReadTurn(idx, version)
		if err != nil || turn.Version != version || len(turn.Messages) != 2 || turn.Messages[0].User == nil || turn.Messages[0].User.Text != fmt.Sprintf("prompt-%04d", version) {
			t.Fatalf("fixture turn %d: %v", version, err)
		}
	}
	first, messages, err := f.backend.ReadWindow(t.Context(), idx.Version, 1, readBenchmarkWindow, false)
	if err != nil || first != f.windowFirst || !reflect.DeepEqual(messages, f.windowMessages) {
		t.Fatalf("fixture bounded history changed: first=%d, err=%v", first, err)
	}
}

// Each operation includes authoritative index loading. The fixture is immutable
// during a sample; setup and validation precede b.Loop and are excluded by it.
func BenchmarkSessionHistoryRead(b *testing.B) {
	for _, turns := range []int{1, 64, 256, 1024} {
		b.Run(fmt.Sprintf("turns=%d", turns), func(b *testing.B) {
			f := newReadBenchmarkFixture(b, turns)
			version := uint64(turns)
			b.Run("Load", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					idx, err := f.store.Load()
					if err != nil || idx.Version != version || len(idx.Receipts) != turns || idx.Receipts[turns-1] != f.latest.Receipt {
						b.Fatalf("incorrect index: %v", err)
					}
				}
			})
			b.Run("LoadState", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					state, err := f.backend.LoadState(b.Context())
					if err != nil || state.Version != version || state.Pending != nil {
						b.Fatalf("incorrect state: %v", err)
					}
				}
			})
			b.Run("ReadTurn", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					turn, err := f.backend.ReadTurn(b.Context(), version)
					if err != nil || Receipt(turn.Receipt) != f.latest.Receipt || turn.Outcome != contract.Succeeded || len(turn.Messages) != 2 || turn.Messages[1].Assistant == nil || len(turn.Messages[1].Assistant.Text) != 512 {
						b.Fatalf("incorrect latest turn: %v", err)
					}
				}
			})
			b.Run("ReadWindow", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					first, messages, err := f.backend.ReadWindow(b.Context(), version, 1, readBenchmarkWindow, false)
					if err != nil || first != f.windowFirst || len(messages) != len(f.windowMessages) || messages[0].User == nil || messages[0].User.Text != f.windowMessages[0].User.Text {
						b.Fatalf("incorrect bounded history: first=%d, err=%v", first, err)
					}
				}
			})
		})
	}
}
