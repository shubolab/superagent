package tui

import (
	"fmt"
	"strings"
	"testing"

	sdk "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/internal/environment"
)

func TestGitDiffSummaryShowsActualChanges(t *testing.T) {
	const body = "diff --git a/totals.go b/totals.go\nindex abc..def 100644\n--- a/totals.go\n+++ b/totals.go\n@@ -1,3 +1,3 @@\n for {\n-\ttotal = price\n+\ttotal += price\n }\n"
	for _, tc := range []struct {
		tool       sdk.ToolRef
		raw, prior string
	}{
		{"git_diff", "{}", ""},
		{"command", `{"argv":["git","diff"]}`, ""},
		{"command", `{"argv":["/bin/sh","-c","go test ./... && git diff"]}`, "ok example.com/cart (cached)\n"},
	} {
		call := sdk.ModelToolCall{Tool: tc.tool, CallID: "c", Arguments: []byte(tc.raw)}
		result := sdk.ToolResult{RunID: "r", CallID: "c", State: sdk.ToolExecutionKnown, Completion: &sdk.ToolCompletion{Outcome: sdk.ToolSucceeded, Content: "exit=0 elapsed=12ms\n" + tc.prior + body}}
		target, preview := environment.CodingPreview(tc.tool, call.Arguments, &result)
		live := toolEventBlock(sdk.ToolEvent{Tool: tc.tool, CallID: "c", Status: sdk.ToolStatusSucceeded, Target: target, Preview: preview}, false)
		final := toolBlockFor(call, sdk.ToolMessage{Tool: tc.tool, Result: result})
		for _, b := range []block{live, final} {
			rows := appendRows(nil, []block{b}, 100, false)
			got := transcriptText(rows)
			if !strings.Contains(got, strings.TrimSpace(tc.prior)) || !strings.Contains(got, "已折叠 6 行") || !strings.Contains(got, "Ctrl+O") || strings.Contains(got, "index abc") {
				t.Fatalf("unclear summary: %s", got)
			}
			assertPriceDiff(t, rows)
		}
		detail := transcriptText(appendRows(nil, []block{final}, 100, true))
		if !strings.Contains(detail, "index abc") || strings.Contains(detail, "已折叠") {
			t.Fatal(detail)
		}
	}
}

func assertPriceDiff(t *testing.T, rows [][]segment) {
	t.Helper()
	for needle, tint := range map[string]tone{"total = price": diffRemovedTone, "total += price": diffAddedTone} {
		found := false
		for _, row := range rows {
			for _, part := range row {
				if strings.Contains(part.text, needle) && part.color == tint {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("missing colored %s: %s", needle, transcriptText(rows))
		}
	}
}

func TestEditPreviewRequiresSuccessfulLocalReceipt(t *testing.T) {
	const detail = "\"totals.go\"\n@@ 第 6 行 @@\n- \"for {\\n\"\n- \"\\ttotal = price\\n\"\n- \"}\\n\"\n+ \"for {\\n\"\n+ \"\\ttotal += price\\n\"\n+ \"}\\n\"\n"
	for _, state := range []sdk.ToolStatus{sdk.ToolStatusSucceeded, sdk.ToolStatusFailed, sdk.ToolStatusRejected, sdk.ToolStatusCancelled, sdk.ToolStatusUnknown} {
		op := &operation{id: "r"}
		p := Approval{RunID: "r", CallID: "c", Tool: "edit", Detail: detail, Reply: make(chan bool, 1)}
		a := &app{views: []*view{{op: op, permission: acceptEdits}}}
		a.requestApproval(p)
		e := sdk.ToolEvent{CallID: "c", Tool: "edit", Target: "totals.go"}
		op.observe(sdk.Event{Seq: 1, Step: 1, Kind: sdk.EventToolDispatched, Tool: &e})
		if got := transcriptText(appendRows(nil, op.blocks(), 100, false)); strings.Contains(got, "price") {
			t.Fatalf("premature diff: %s", got)
		}
		e.Status, e.Preview = state, "替换 1 处"
		op.observe(sdk.Event{Seq: 2, Step: 1, Kind: sdk.EventToolCompleted, Tool: &e})
		rows := appendRows(nil, op.blocks(), 100, false)
		if state == sdk.ToolStatusSucceeded {
			assertPriceDiff(t, rows)
			if strings.Contains(transcriptText(rows), "for {") {
				t.Fatal("unchanged context shown as replacement")
			}
		} else if strings.Contains(transcriptText(rows), "price") {
			t.Fatal("displayed uncommitted edit")
		}
		if len(op.editPreviews) != 0 {
			t.Fatal("leftover edit can leak into a later step")
		}
	}
	hash := strings.Repeat("a", 64)
	args := fmt.Sprintf(`{"path":"totals.go","sha256":"%s","old":"total = price","new":"total += price"}`, hash)
	call := sdk.ModelToolCall{Tool: "edit", CallID: "c", Arguments: []byte(args)}
	result := sdk.ToolResult{RunID: "r", CallID: "c", State: sdk.ToolExecutionKnown, Completion: &sdk.ToolCompletion{Outcome: sdk.ToolSucceeded, Content: "写入 totals.go · sha256=" + hash + "\n" + detail}}
	if _, preview := environment.CodingPreview("edit", call.Arguments, &result); preview != "替换 1 处" {
		t.Fatalf("SDK preview contains edit: %q", preview)
	}
	b := toolBlockFor(call, sdk.ToolMessage{Tool: "edit", Result: result})
	assertPriceDiff(t, appendRows(nil, []block{b}, 100, false))
	result.Completion.Content = "内容没有变化"
	b = toolBlockFor(call, sdk.ToolMessage{Tool: "edit", Result: result})
	if len(b.changes) > 0 {
		t.Fatal("displayed unchanged file")
	}
}
