//go:build darwin || linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/internal/durable"
)

func commandNativeThinkingRecovery(t *testing.T, binary string) {
	s := newSearchCase(t, binary)
	old := s.start(s.workspace, "hold-receipt")
	old.ready()
	old.send("native thinking\r")
	call := s.wire.next("native thinking")
	signature := "fixture-signature"
	sealed := "fixture-redacted"
	reply := wireStart +
		wireEvent("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "thinking", "thinking": ""}}) +
		wireEvent("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "signature_delta", "signature": signature}}) +
		wireBlockEnd(0) + wireText(1, "检查前") +
		wireEvent("content_block_start", map[string]any{"index": 2, "content_block": map[string]any{"type": "text", "text": ""}}) + wireBlockEnd(2) +
		wireEvent("content_block_start", map[string]any{"index": 3, "content_block": map[string]any{"type": "redacted_thinking", "data": sealed}}) +
		wireBlockEnd(3) + wireSearch(4, "signed_search", "docs/health.txt", "status") + wireText(5, "检查后") + wireFinish("tool_use")
	call.reply <- wireReply{prefix: reply}
	id := s.awaitProbe("receipt-ready").Run
	before := s.checkpoint(id)
	if before.Pending == nil || before.Pending.Continuation == nil || before.Pending.Continuation.RunID != id {
		t.Fatal("native continuation did not reach the original tool checkpoint")
	}
	frame := old.expect("[甲 · 运行中]", "工具 · search")
	rejectFrame(t, frame, signature)
	rejectFrame(t, frame, sealed)
	old.stop(true)
	s.file("docs/health.txt", "status=changed\n")

	current := s.start(s.workspace, "probe")
	current.expect("[甲 · 可继续]", "RunID "+string(id))
	s.wire.count("native thinking", 1)
	current.send("\r")
	resumed := s.wire.next("native thinking")
	if report := resumed.report(t, "signed_search"); len(report.Matches) != 1 || report.Matches[0].Preview != "status=ready" {
		t.Fatal("resumed tool result did not come from the original receipt")
	}
	if len(resumed.request.Messages) != 3 || resumed.request.Messages[1].Role != "assistant" {
		t.Fatal("missing replayed assistant turn")
	}
	blocks := resumed.request.Messages[1].Content
	if len(blocks) != 5 || blocks[0].Type != "thinking" || blocks[0].Thinking == nil || *blocks[0].Thinking != "" || blocks[0].Signature != signature ||
		blocks[1].Type != "text" || blocks[1].Text != "检查前" || blocks[2].Type != "redacted_thinking" || blocks[2].Data != sealed ||
		blocks[3].Type != "tool_use" || blocks[3].ID != "signed_search" || blocks[4].Type != "text" || blocks[4].Text != "检查后" {
		t.Fatalf("replayed the wrong assistant block layout: %+v", blocks)
	}
	resumed.answer("native continuation complete")
	frame = current.expect("[甲 · 已完成]", "助手 · native continuation complete")
	rejectFrame(t, frame, signature)
	rejectFrame(t, frame, sealed)
	current.stop(false)
	finished := s.checkpoint(id)
	verifyRun(t, finished, id, sdk.Succeeded, 2)
	if s.index("甲", 1, "").Receipts[0].RunID != id {
		t.Fatal("history committed a different Run")
	}
	terminal, err := json.Marshal(finished)
	must(t, err)
	if strings.Contains(string(terminal), signature) || strings.Contains(string(terminal), sealed) {
		t.Fatal("finished checkpoint or result retained thinking")
	}
	s.probeCount("execute", id, 1)
	s.probeCount("query", id, 1)
	s.wire.count("native thinking", 2)
}

func commandNativeThinkingMultiRound(t *testing.T, binary string) {
	for _, tc := range []struct {
		name, fault string
		conflict    bool
	}{
		{"two lost replies", "hold-receipt", false},
		{"duplication in a live stream", "probe", true},
		{"restart before dispatch", "hold-prepare", false},
		{"duplication in a saved batch", "hold-prepare", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSearchCase(t, binary)
			const input = "signed multi-round"
			const firstID, secondID = "signed_first", "signed_second"
			first := s.start(s.workspace, "hold-receipt")
			first.ready()
			first.send(input + "\r")
			s.wire.next(input).reply <- wireReply{prefix: signedSearch(firstID)}
			id := s.awaitProbe("receipt-ready").Run
			first.stop(true)

			second := s.start(s.workspace, tc.fault)
			second.expect("[甲 · 可继续]", "RunID "+string(id))
			second.send("\r")
			call := s.wire.next(input)
			assertSignedTurn(t, call, 1, firstID)
			if tc.fault == "probe" {
				call.reply <- wireReply{prefix: signedSearch(firstID)}
				assertSignedConflict(t, s, second, id, input)
				return
			}
			call.reply <- wireReply{prefix: signedSearch(secondID)}
			if tc.fault == "hold-prepare" {
				s.awaitProbe("prepare-ready")
				if record := s.checkpoint(id); record.Pending == nil || record.Intent != nil {
					t.Fatal("expected the signed batch before a durable tool intent")
				}
				s.probeCount("execute", id, 1)
			} else {
				for deadline := time.Now().Add(7 * time.Second); time.Now().Before(deadline); {
					if len(s.probes("receipt-ready", id)) == 2 {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
				s.probeCount("receipt-ready", id, 2)
			}
			second.stop(true)
			if tc.conflict {
				// A pre-check implementation could have saved this batch before dispatch.
				path := s.checkpointPath(id)
				var saved map[string]json.RawMessage
				must(t, durable.Read(path, &saved))
				pending := s.checkpoint(id).Pending
				pending.ToolCalls[0].CallID = "anthropic:2:" + firstID
				data, err := json.Marshal(pending)
				must(t, err)
				saved["Pending"] = data
				_, err = durable.Write(path, saved)
				must(t, err)
			}

			last := s.start(s.workspace, "probe")
			last.expect("[甲 · 可继续]", "RunID "+string(id))
			last.send("\r")
			if tc.conflict {
				assertSignedConflict(t, s, last, id, input)
				return
			}
			final := s.wire.next(input)
			assertSignedTurn(t, final, 1, firstID)
			assertSignedTurn(t, final, 3, secondID)
			final.answer("both signatures continued")
			last.expect("[甲 · 已完成]", "助手 · both signatures continued")
			last.stop(false)
			s.probeCount("invoke", id, 2)
			s.probeCount("execute", id, 2)
			queries := 1
			if tc.fault == "hold-receipt" {
				queries = 2
			}
			s.probeCount("query", id, queries)
			s.wire.count(input, 3)
			assertPrivateThinkingCleared(t, s, id, firstID, secondID)
		})
	}
}

func signedSearch(wireID string) string {
	return wireStart + wireEvent("content_block_start", map[string]any{
		"index": 0, "content_block": map[string]any{"type": "thinking", "thinking": "private-" + wireID},
	}) + wireEvent("content_block_delta", map[string]any{
		"index": 0, "delta": map[string]any{"type": "signature_delta", "signature": "proof-" + wireID},
	}) + wireBlockEnd(0) + wireSearch(1, wireID, "docs/health.txt", "status") + wireFinish("tool_use")
}

func assertSignedTurn(t *testing.T, call *wireCall, at int, wireID string) {
	t.Helper()
	m := call.request.Messages
	if len(m) <= at+1 || len(m[at].Content) != 2 || len(m[at+1].Content) != 1 {
		t.Fatal("missing signed turn or tool result")
	}
	thinking, tool, result := m[at].Content[0], m[at].Content[1], m[at+1].Content[0]
	if thinking.Type != "thinking" || thinking.Thinking == nil || *thinking.Thinking != "private-"+wireID ||
		thinking.Signature != "proof-"+wireID || tool.ID != wireID || result.ToolUseID != wireID || !strings.Contains(result.Content, "status=ready") {
		t.Fatal("signed turn or original receipt changed")
	}
}

func assertSignedConflict(t *testing.T, s *searchCase, app *cliProcess, id sdk.RunID, input string) {
	t.Helper()
	app.expect("[甲 · 运行失败]", "模型回复格式错误")
	app.stop(false)
	result := s.checkpoint(id).Result
	if result == nil || result.Stop == nil || result.Stop.Code != sdk.StopModelProtocol {
		t.Fatal("expected conflict to stop at the adapter")
	}
	s.probeCount("invoke", id, 1)
	s.probeCount("execute", id, 1)
	s.probeCount("query", id, 1)
	s.wire.count(input, 2)
	assertPrivateThinkingCleared(t, s, id, "signed_first", "signed_second")
}

func assertPrivateThinkingCleared(t *testing.T, s *searchCase, id sdk.RunID, wireIDs ...string) {
	t.Helper()
	if s.index("甲", 1, "").Receipts[0].RunID != id {
		t.Fatal("history used a different RunID")
	}
	paths, err := filepath.Glob(filepath.Join(s.state, "sessions", "*.session.jsonl"))
	must(t, err)
	if len(paths) == 0 {
		t.Fatal("missing session history")
	}
	checkpoint, err := os.ReadFile(s.checkpointPath(id))
	must(t, err)
	for _, path := range paths {
		history, err := os.ReadFile(path)
		must(t, err)
		for _, wireID := range wireIDs {
			for _, private := range []string{"Continuation", "private-" + wireID, "proof-" + wireID} {
				if strings.Contains(string(history), private) || strings.Contains(string(checkpoint), private) {
					t.Fatal("persisted terminal or history retained signed thinking")
				}
			}
		}
	}
}
