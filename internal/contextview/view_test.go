package contextview

import (
	"strings"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
)

func TestThresholdsForDocumentedWindow(t *testing.T) {
	trigger, target := Thresholds(116000, contract.ContextCompactionPolicy{TriggerRatio: .9, TargetRatio: .7})
	if trigger != 104400 || target != 81200 {
		t.Fatalf("trigger %d, target %d", trigger, target)
	}
}

func TestProtectedToolBlockAndPendingSource(t *testing.T) {
	messages := []contract.Message{
		{User: &contract.UserMessage{Text: "original"}},
		{Assistant: &contract.AssistantMessage{ToolCalls: []contract.ModelToolCall{{CallID: "pair"}}}},
		{Tool: &contract.ToolMessage{Result: contract.ToolResult{CallID: "pair"}}},
		{User: &contract.UserMessage{Text: "latest"}},
	}
	blocks := Blocks(messages, []int{2})
	if len(blocks) != 3 || !blocks[0].Protected || !blocks[1].Protected || !blocks[2].Protected {
		t.Fatalf("failed to protect pinned tool block and users")
	}
	repo := NewStore(3)
	ref, raw := repo.Register(blocks[0])
	if raw != "original" {
		t.Fatal("source differs from original text")
	}
	if _, err := repo.ReadSource(t.Context(), ref, 0, 3); err != contract.ErrContextSourceUnavailable {
		t.Fatalf("pending source returned %v", err)
	}
	again, _ := repo.Register(blocks[0])
	if ref != again {
		t.Fatalf("unstable refs %q and %q", ref, again)
	}
}

func TestSnapshotRestoresShortenedBlocksAndPreviousReferences(t *testing.T) {
	blocks := Blocks([]contract.Message{
		{Assistant: &contract.AssistantMessage{Text: "previous"}},
		{Assistant: &contract.AssistantMessage{ToolCalls: []contract.ModelToolCall{{CallID: "pair"}}}},
		{Tool: &contract.ToolMessage{Result: contract.ToolResult{CallID: "pair", Completion: &contract.ToolCompletion{Content: strings.Repeat("x", 100)}}}},
		{Assistant: &contract.AssistantMessage{Text: "candidate"}},
		{User: &contract.UserMessage{Text: "protected"}},
	}, nil)
	store := NewStore(4096)
	first, _ := store.Register(blocks[0])
	store.Publish([]contract.ContextSourceRef{first})
	second, raw := store.Register(blocks[1])
	candidate, _ := store.Register(blocks[2])
	snapshot := store.Snapshot(View{Shortened: map[int]contract.ContextSourceRef{1: second}})
	restored, view, ok := snapshot.Restore(blocks, 4096)
	if !ok || view.Shortened[1] != second || len(view.Hidden) != 0 || len(view.Shortened) != 1 {
		t.Fatalf("recovered view: %+v", view)
	}
	for ref, want := range map[contract.ContextSourceRef]string{first: "previous", second: raw} {
		page, err := restored.ReadSource(t.Context(), ref, 0, 4096)
		if err != nil || !page.EOF || string(page.Content) != want {
			t.Fatalf("source %s: %+v, %v", ref, page, err)
		}
	}
	if _, err := restored.ReadSource(t.Context(), candidate, 0, 4096); err != contract.ErrContextSourceUnavailable {
		t.Fatalf("unpublished source became available: %v", err)
	}
	if ref, _ := restored.Register(blocks[1]); ref != second {
		t.Fatal("shortened block lost its stable handle")
	}
	for start, ref := range map[int]contract.ContextSourceRef{2: candidate, 3: first, 4: candidate} {
		snapshot.Sources[start] = SourceBinding{Ref: ref}
		if _, _, ok := snapshot.Restore(blocks, 4096); ok {
			t.Fatalf("accepted invalid reference at %d", start)
		}
		delete(snapshot.Sources, start)
	}
}
