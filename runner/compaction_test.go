package runner

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/shubolab/superagent/internal/contextview"
	"github.com/shubolab/superagent/internal/contract"
	"github.com/shubolab/superagent/internal/durable"
)

func TestStaleCompactionViewCannotPublish(t *testing.T) {
	s := newState(contract.StartRequest{ID: "run"}, limits{}, time.Now().Add(time.Minute), 1024)
	defer s.cancel()
	s.compaction = &compactionState{sources: contextview.NewStore(3)}
	source, _ := s.compaction.sources.Register(contextview.Block{Start: 0, Messages: s.messages})
	s.messages = append(s.messages, contract.Message{Assistant: &contract.AssistantMessage{Text: "new"}})
	old := checkedView{view: contextview.View{
		Summary: []contract.ContextSummaryEntry{{Section: "decisions", Text: "stale", Sources: []contract.ContextSourceRef{source}}},
	}}
	if rejected, ok := (&Runner{}).acceptView(s, 1, old, limits{}, contract.ContextCompactionDiagnostic{}); ok || !errors.Is(rejected.err, errMessageVersionChanged) {
		t.Fatalf("stale candidate accepted: %v, %v", ok, rejected.err)
	}
	if _, err := s.compaction.sources.ReadSource(t.Context(), source, 0, 3); !errors.Is(err, contract.ErrContextSourceUnavailable) {
		t.Fatalf("stale source published: %v", err)
	}
}

func TestCompactionCommitPrecedesSourcePublication(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{true: "write-failure", false: "before-main-request"}[fail], func(t *testing.T) {
			req := contract.StartRequest{ID: "run", Model: "chat", Tools: []contract.ToolRef{"source"},
				History: []contract.Message{{Assistant: &contract.AssistantMessage{Text: "evidence"}}}}
			s := newState(req, limits{}, time.Now().Add(time.Minute), 1024)
			defer s.cancel()
			policy := contract.ModelContextPolicy{MaxOutputTokens: 20, Compaction: &contract.ContextCompactionPolicy{
				TriggerRatio: .8, TargetRatio: .5, SummaryMaxTokens: 40, SummaryMaxBytes: 256,
				MaxCompactionsPerRun: 2, SourcePageBytes: 32, SourceTool: "source",
			}}
			s.compaction = newCompaction(policy.Compaction)
			s.compaction.attempts = 1
			path := t.TempDir()
			if !fail {
				path = filepath.Join(path, "run")
			}
			s.checkpoint = &runCheckpoint{path: path, data: checkpoint{ModelInFlight: true, ModelAdmitted: true, Step: 1,
				Compaction: &compactionCheckpoint{Policy: policy}}}
			ref, _ := s.compaction.sources.Register(contextview.Block{Start: 0, Messages: req.History})
			chosen := checkedView{req: contract.ModelRequest{Step: 2}, view: contextview.View{
				Hidden:  map[int]bool{0: true},
				Summary: []contract.ContextSummaryEntry{{Section: "decisions", Text: "short", Sources: []contract.ContextSourceRef{ref}}},
			}}
			left := limits{ModelRequests: 2, ModelInput: 2000, Output: 900}
			_, ok := (&Runner{}).acceptView(s, 2, chosen, left, contract.ContextCompactionDiagnostic{Step: 1, Selection: "summary"})
			if fail {
				if ok || !errors.Is(s.checkpointErr, contract.ErrRecoveryStorage) {
					t.Fatalf("accepted=%v, checkpoint=%v", ok, s.checkpointErr)
				}
				if _, err := s.compaction.sources.ReadSource(t.Context(), ref, 0, 32); !errors.Is(err, contract.ErrContextSourceUnavailable) {
					t.Fatalf("failed checkpoint published a reference: %v", err)
				}
				return
			}
			var record checkpoint
			if err := durable.Read(path, &record); err != nil || !ok || record.Step != 2 || record.ModelInFlight || record.ModelAdmitted || record.Balance != left {
				t.Fatalf("summary not settled atomically: %+v, %v", record, err)
			}
			c, err := record.Compaction.restore(s)
			if err != nil || c.attempts != 1 || c.lastVersion != 2 || len(c.diagnostics) != 1 || !c.view.Hidden[0] {
				t.Fatalf("recovered compaction: %+v, %v", c, err)
			}
			page, err := c.sources.ReadSource(t.Context(), ref, 0, 32)
			if err != nil || string(page.Content) != "evidence" {
				t.Fatalf("recovered source: %+v, %v", page, err)
			}
		})
	}
}
