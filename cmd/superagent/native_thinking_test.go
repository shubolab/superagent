//go:build darwin || linux

package main

import (
	"encoding/json"
	"strings"
	"testing"

	sdk "github.com/shubolab/superagent"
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
		wireEvent("content_block_start", map[string]any{"index": 2, "content_block": map[string]any{"type": "redacted_thinking", "data": sealed}}) +
		wireBlockEnd(2) + wireSearch(3, "signed_search", "docs/health.txt", "status") + wireText(4, "检查后") + wireFinish("tool_use")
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
