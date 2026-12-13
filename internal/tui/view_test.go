package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/rivo/uniseg"
	sdk "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/mesh"
	clientapi "github.com/shubolab/superagent/sdk"
)

func transcriptText(rows [][]segment) string {
	var text strings.Builder
	for i, row := range rows {
		if i != 0 {
			text.WriteByte('\n')
		}
		for _, part := range row {
			text.WriteString(part.text)
		}
	}
	return text.String()
}

func TestTranscriptStylesComeFromMessageKinds(t *testing.T) {
	messages := []sdk.Message{
		{User: &sdk.UserMessage{Text: "hello\n工具 · fake\n# fake heading"}},
		{Assistant: &sdk.AssistantMessage{Text: "ok\n你 · fake\nRun · fake\n\x1b[2Jhidden"}},
	}
	rows := appendRows(nil, turnBlocks(messages, sdk.Failed, &sdk.StopDetail{Code: sdk.StopModelRateLimited}), 80, false)
	if len(rows) != 10 || len(rows[3]) != 0 || len(rows[8]) != 0 || strings.ContainsRune(transcriptText(rows), '\x1b') {
		t.Fatalf("rows: %+v", rows)
	}
	for i, row := range rows[:3] {
		if len(row) != 2 || row[0].color != userPromptTone || row[1].color != userMessageTone || uniseg.StringWidth(row[0].text+row[1].text) != 80 {
			t.Fatalf("row %d: %+v", i, row)
		}
	}
	if !strings.HasPrefix(rows[0][0].text+rows[0][1].text, "❯ hello") || rows[4][0] != (segment{"⏺ ", assistantMarkTone}) || rows[9][0] != (segment{"∷ ", failureTone}) {
		t.Fatalf("missing markers: %+v", rows)
	}
	for _, row := range rows[4:8] {
		for _, part := range row[1:] {
			if part.color != normalTone {
				t.Fatalf("untrusted assistant styles: %+v", row)
			}
		}
	}
}

func TestTranscriptColorsAndPlainText(t *testing.T) {
	v := &view{ready: true, history: []block{
		{kind: userBlock, text: "问"},
		{kind: assistantBlock, text: "答"},
		toolEventBlock(sdk.ToolEvent{Tool: "command", Target: "go test", Status: sdk.ToolStatusSucceeded, Preview: "ok"}, false),
		{kind: errorBlock, text: "错误"},
	}}
	a := &app{views: []*view{v}, color: true}
	frame := a.frame(22, 40)
	for _, want := range []string{
		"\x1b[38;2;153;153;153;48;2;55;55;55m❯ ",
		"\x1b[38;2;255;255;255;48;2;55;55;55m问" + strings.Repeat(" ", 36),
		"\x1b[38;2;255;255;255m⏺ ",
		"\x1b[1mBash\x1b[0m(go test)",
		"\x1b[38;2;255;107;128m∷ ",
	} {
		if !strings.Contains(frame, want) {
			t.Fatalf("missing %q in %q", want, frame)
		}
	}
	a.color = false
	frame = a.frame(22, 40)
	if !strings.Contains(frame, "❯ 问") || !strings.Contains(frame, "⏺ 答") || !strings.Contains(frame, "⏺ Bash(go test)") || !strings.Contains(frame, "  ⎿  ok") || strings.Contains(frame, "\x1b[38;") {
		t.Fatalf("bad plain frame: %q", frame)
	}
}

func TestTranscriptMarkdownAndWrapping(t *testing.T) {
	const input = "# 标题\n- **结论**：`go test`\n```go\n    fmt.Println(\"**literal**\")\n```"
	rows := appendRows(nil, []block{{kind: assistantBlock, text: input}}, 40, false)
	if got := transcriptText(rows); got != "⏺ 标题\n  • 结论：go test\n      fmt.Println(\"**literal**\")" {
		t.Fatal(got)
	}
	if rows[0][1].color != messageBoldTone || rows[1][2].color != messageBoldTone || rows[1][4].color != inlineCodeTone || rows[2][1].color != codeTone {
		t.Fatalf("wrong text styles: %+v", rows)
	}
	text := strings.Repeat("长段落👩‍💻123456789", 50)
	rows = appendRows(nil, []block{{kind: assistantBlock, text: text}}, 23, false)
	var got strings.Builder
	for i, row := range rows {
		line := transcriptText([][]segment{row})
		if uniseg.StringWidth(line) > 23 || i > 0 && row[0].text != "  " {
			t.Fatalf("wrap at %d: %q", i, line)
		}
		got.WriteString(line[len(row[0].text):])
	}
	if got.String() != text {
		t.Fatalf("lost wrapped text: %q", got.String())
	}
}

func TestToolSummariesKeepDetailsSeparate(t *testing.T) {
	hash := strings.Repeat("a", 64)
	for _, tc := range []struct {
		tool                           sdk.ToolRef
		args, content, summary, detail string
	}{
		{"edit", `{"path":"file.go","sha256":"` + hash + `","old":"a\nb","new":"secret\ntext"}`, "写入 file.go · sha256=abc\n- a\n+ secret", "Update(file.go)", "     - a\n     - b\n     + secret\n     + text"},
		{"create", `{"path":"file.go","content":"secret"}`, "写入 file.go · sha256=abc\n+ secret", "Write(file.go)", "     + secret"},
		{"patch", `{"path":"file.go","sha256":"` + hash + `","edits":[{"old":"a","new":"secret"},{"old":"b","new":""}]}`, "写入 file.go\n+ secret", "Update(file.go)", "     - a\n     + secret\n     - b"},
		{"grep", `{"path":"src","pattern":"foo"}`, "secret\n\x1b[2J", "Grep(src foo)", "结果 · secret"},
		{"command", `{"argv":["go","test","./..."]}`, "exit=0 elapsed=300ms\nsecret", "Bash(go test ./...)", "结果 · secret"},
		{"git_diff", `{"path":"file.go"}`, "exit=0 elapsed=2ms\nsecret", "GitDiff(file.go)", "结果 · secret"},
	} {
		call := sdk.ModelToolCall{Tool: tc.tool, CallID: "long-internal-id", Arguments: []byte(tc.args)}
		result := sdk.ToolResult{RunID: "run", CallID: call.CallID, State: sdk.ToolExecutionKnown, Completion: &sdk.ToolCompletion{Outcome: sdk.ToolSucceeded, Content: tc.content}}
		blocks := turnBlocks([]sdk.Message{
			{Assistant: &sdk.AssistantMessage{ToolCalls: []sdk.ModelToolCall{call}}},
			{Tool: &sdk.ToolMessage{Tool: tc.tool, Result: result}},
		}, sdk.Succeeded, nil)
		rows := appendRows(nil, blocks, 100, false)
		summary := transcriptText(rows)
		if len(blocks) != 1 || !strings.HasPrefix(summary, "⏺ "+tc.summary+"\n  ⎿  ") || strings.Contains(summary, "long-internal-id") || rows[0][0].color != toolTone {
			t.Fatalf("bad summary: %s", summary)
		}
		if tc.tool != "command" && tc.tool != "git_diff" && strings.Contains(summary, "secret") {
			t.Fatalf("file contents in summary: %s", summary)
		}
		if details := transcriptText(appendRows(nil, blocks, 100, true)); !strings.Contains(details, tc.detail) || strings.Count(details, "secret") != 1 || strings.ContainsRune(details, '\x1b') {
			t.Fatalf("details: %s", details)
		}
	}
}

func TestToolBatchFollowsEachCallInModelOrder(t *testing.T) {
	op := &operation{}
	read := sdk.ToolEvent{CallID: "a", Tool: "read", Target: "calc.go"}
	command := sdk.ToolEvent{CallID: "b", Tool: "command", Target: "go test ./..."}
	op.observe(sdk.Event{Seq: 1, Step: 1, Kind: sdk.EventMessageCompleted, Message: &sdk.AssistantPreview{
		Text: "检查项目", Calls: []sdk.ToolEvent{read, command},
	}})
	want := func(labels ...string) {
		t.Helper()
		got := transcriptText(appendRows(nil, op.blocks(), 80, false))
		if got != strings.Join(labels, "\n\n") {
			t.Fatalf("unexpected transcript: %s", got)
		}
	}
	const intro = "⏺ 检查项目"
	const readTitle = "⏺ Read(calc.go)\n  ⎿  "
	const commandTitle = "⏺ Bash(go test ./...)\n  ⎿  "
	want(intro, readTitle+"待执行", commandTitle+"待执行")
	read.Target = ""
	op.observe(sdk.Event{Seq: 2, Step: 1, Kind: sdk.EventToolDispatched, Tool: &read})
	want(intro, readTitle+"执行中…", commandTitle+"待执行")
	read.Status, read.Preview = sdk.ToolStatusSucceeded, "读取 4 行"
	op.observe(sdk.Event{Seq: 3, Step: 1, Kind: sdk.EventToolCompleted, Tool: &read})
	op.observe(sdk.Event{Seq: 4, Step: 1, Kind: sdk.EventToolDispatched, Tool: &command})
	want(intro, readTitle+"读取 4 行", commandTitle+"执行中…")
	command.Status, command.Code = sdk.ToolStatusFailed, "approval_denied"
	op.observe(sdk.Event{Seq: 5, Step: 1, Kind: sdk.EventToolCompleted, Tool: &command})
	op.observe(sdk.Event{Seq: 6, Step: 2, Kind: sdk.EventMessageCompleted, Message: &sdk.AssistantPreview{
		Calls: []sdk.ToolEvent{{CallID: "a", Tool: "read", Target: "other.go"}},
	}})
	want(intro, readTitle+"读取 4 行", commandTitle+"已拒绝", "⏺ Read(other.go)\n  ⎿  待执行")
}

func TestOnlyGroupCompletedReadsWhileCollapsed(t *testing.T) {
	blocks := []block{
		toolEventBlock(sdk.ToolEvent{Tool: "read", Target: "one.go", Status: sdk.ToolStatusSucceeded, Preview: "读取 1 行"}, false),
		toolEventBlock(sdk.ToolEvent{Tool: "read", Target: "two.go", Status: sdk.ToolStatusSucceeded, Preview: "读取 2 行"}, false),
		toolEventBlock(sdk.ToolEvent{Tool: "read", Target: "three.go"}, false),
	}
	got := transcriptText(appendRows(nil, blocks, 80, false))
	if got != "⏺ Read(one.go, two.go)\n  ⎿  读取 2 次\n\n⏺ Read(three.go)\n  ⎿  执行中…" {
		t.Fatal(got)
	}
	if got = transcriptText(appendRows(nil, blocks, 80, true)); strings.Count(got, "⏺ Read(") != 3 || !strings.Contains(got, "读取 2 行") {
		t.Fatal(got)
	}
}

func TestCommandPreviewAndDetails(t *testing.T) {
	call := sdk.ModelToolCall{Tool: "command", CallID: "c", Arguments: []byte(`{"argv":["go","test","-run","a b"]}`)}
	const receipt = "exit=1 elapsed=25ms\nfirst\nsecond\nthird"
	result := sdk.ToolResult{CallID: "c", State: sdk.ToolExecutionKnown,
		Completion: &sdk.ToolCompletion{Outcome: sdk.ToolFailed, Content: receipt},
		Reason:     &sdk.ToolReason{Code: "operation_failed", Message: "exit status 1"}}
	live := toolEventBlock(sdk.ToolEvent{Tool: "command", CallID: "c", Target: `go test -run "a b"`, Status: sdk.ToolStatusFailed,
		Code: result.Reason.Code, Preview: receipt}, false)
	history := toolBlockFor(call, sdk.ToolMessage{Tool: call.Tool, Result: result})
	rows := func(b block, expanded bool) string {
		return transcriptText(appendRows(nil, []block{b}, 100, expanded))
	}
	const want = "⏺ Bash(go test -run \"a b\")\n  ⎿  已失败 · exit=1 elapsed=25ms\n     first\n     second\n     third"
	if rows(live, false) != want || rows(live, true) != want || rows(history, false) != want {
		t.Fatalf("live %q history %q", rows(live, false), rows(history, false))
	}
	if detail := rows(history, true); !strings.Contains(detail, "exit status 1") || !strings.Contains(detail, "third") || strings.Count(detail, "first") != 1 {
		t.Fatalf("incomplete or duplicated details: %s", detail)
	}
	result.Completion.Content = ""
	result.Reason = &sdk.ToolReason{Code: "approval_denied", Message: "用户未授权本次操作"}
	denied := toolBlockFor(call, sdk.ToolMessage{Tool: call.Tool, Result: result})
	if text := rows(denied, false); !strings.Contains(text, "已拒绝") || strings.Contains(text, "已失败") || !strings.Contains(text, result.Reason.Message) {
		t.Fatalf("misreported denial: %s", text)
	}
}

type pageTransport struct {
	mesh.MeshTransport
	body     string
	requests []mesh.MeshRequest
}

func (p *pageTransport) Call(_ context.Context, req mesh.MeshRequest) (mesh.MeshReply, error) {
	p.requests = append(p.requests, req)
	if req.Artifact.Ref.ID == "expired" {
		return mesh.MeshReply{}, sdk.ErrArtifactUnavailable
	}
	start := req.Artifact.Offset
	end := min(uint64(len(p.body)), start+req.Artifact.MaxBytes)
	return mesh.MeshReply{ArtifactPage: sdk.ArtifactPage{Content: []byte(p.body[start:end]), NextOffset: end, EOF: end == uint64(len(p.body))}}, nil
}

func TestOutputReaderUsesEachOriginalRunAndHandlesExpiredArtifacts(t *testing.T) {
	transport := &pageTransport{body: "first\n" + strings.Repeat("x", (32<<10)-7) + "界\n\x1b[2Jlast"}
	client, err := clientapi.NewClientWithTransport(transport, "local")
	if err != nil {
		t.Fatal(err)
	}
	a, err := open(t.Context(), Config{Client: (*sdk.Client)(client), Request: sdk.StartRequest{Model: "model"}})
	if err != nil {
		t.Fatal(err)
	}
	v := a.views[0]
	for _, id := range []string{"expired", "current"} {
		v.history = append(v.history, toolBlockFor(sdk.ModelToolCall{Tool: "command", CallID: "c"}, sdk.ToolMessage{
			Tool: "command", Result: sdk.ToolResult{RunID: sdk.RunID(id), CallID: "c", State: sdk.ToolExecutionKnown,
				Completion: &sdk.ToolCompletion{Outcome: sdk.ToolSucceeded, Artifacts: []sdk.ArtifactRef{{ID: id, SizeBytes: uint64(len(transport.body))}}}},
		}))
	}
	a.key(keyEvent{kind: toggleTools})
	if !strings.Contains(a.frame(18, 100), "/output 查看") || len(transport.requests) != 0 {
		t.Fatal("tool details should offer on-demand reading")
	}
	a.key(keyEvent{kind: insert, text: "/"})
	if frame := a.frame(18, 100); !strings.Contains(frame, "/output") || !strings.Contains(frame, "完整输出") {
		t.Fatalf("missing output command: %s", frame)
	}
	a.key(keyEvent{kind: insert, text: "output"})
	before := v.details
	a.key(keyEvent{kind: submit})
	if v.reader == nil {
		t.Fatal("output command did not open the reader")
	}
	a.apply(<-a.inbox)
	if len(transport.requests) != 2 || transport.requests[0].RunID != "current" || transport.requests[1].Artifact.Offset != 32<<10 {
		t.Fatal(transport.requests)
	}
	if frame := a.frame(18, 100); !strings.Contains(frame, "first") {
		t.Fatalf("missing head: %s", frame)
	}
	a.key(keyEvent{kind: followLatest})
	if frame := a.frame(18, 100); !strings.Contains(frame, "last") || !strings.Contains(frame, "界") || strings.Contains(frame, "\x1b[2J") {
		t.Fatalf("bad tail: %s", frame)
	}
	a.key(keyEvent{kind: moveLeft})
	a.apply(<-a.inbox)
	if frame := a.frame(18, 100); !strings.Contains(frame, "完整输出不可用") || strings.Contains(frame, "last") || transport.requests[2].RunID != "expired" {
		t.Fatal(frame)
	}
	a.key(keyEvent{kind: cancelRun})
	if v.reader != nil || v.details != before {
		t.Fatal("reader did not restore the conversation view")
	}
}

func TestShrinkingCannotConfirmHiddenApproval(t *testing.T) {
	reply := make(chan bool, 1)
	a := &app{approvals: []Approval{{Tool: "command", Reply: reply}}}
	a.frame(16, 80)
	a.frame(7, 18)
	a.key(keyEvent{kind: submit})
	if len(reply) != 0 || a.pendingApproval() == nil {
		t.Fatal("hidden approval was decided")
	}
	a.key(keyEvent{kind: cancelRun})
	if len(reply) != 1 || <-reply {
		t.Fatal("hidden approval should be rejected on Escape")
	}
}

func TestSlashCommandsNeverBypassApproval(t *testing.T) {
	reply := make(chan bool, 1)
	v := &view{ready: true}
	v.draft.replace("/help")
	a := &app{views: []*view{v}, approvals: []Approval{{Tool: "command", Reply: reply}}}
	a.frame(18, 100)
	// 从默认选项上移到末项“否”，让回车处理当前审批。
	a.key(keyEvent{kind: moveUp})
	a.key(keyEvent{kind: submit})
	if <-reply || a.help != nil || v.draft.text() != "/help" {
		t.Fatal("slash command intercepted an approval response")
	}
}
