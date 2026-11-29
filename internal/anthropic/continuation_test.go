package anthropic

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
)

func TestContinuationBindsTheOriginalRequest(t *testing.T) {
	c := &Client{endpoint: "https://fixture.invalid/v1/messages", tokens: 256}
	req := contract.ModelRequest{RunID: "original", Messages: []contract.Message{{User: &contract.UserMessage{Text: "original question"}}}}
	prefix, err := c.encode("native", req)
	if err != nil {
		t.Fatal(err)
	}
	thinking := ""
	layout, err := json.Marshal([]replayPart{
		{Kind: "thinking", Block: &block{Type: "thinking", Thinking: &thinking, Signature: "fixture"}},
		{Kind: "tool_use"},
	})
	if err != nil {
		t.Fatal(err)
	}
	call := contract.ModelToolCall{CallID: "anthropic:1:toolu_fixture", Tool: "search", Arguments: json.RawMessage(`{}`)}
	req.Messages = append(req.Messages, contract.Message{Assistant: &contract.AssistantMessage{
		ToolCalls:    []contract.ModelToolCall{call},
		Continuation: &contract.ModelContinuation{RunID: req.RunID, Data: layout, Binding: c.continuationBinding(req.RunID, prefix.body)},
	}}, contract.Message{Tool: &contract.ToolMessage{Tool: call.Tool, Result: contract.ToolResult{CallID: call.CallID}}})
	if _, err := c.encode("native", req); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct {
		name string
		edit func(*continuationFixture)
	}{
		{"history", func(f *continuationFixture) { f.req.Messages[0].User = &contract.UserMessage{Text: "another question"} }},
		{"instructions", func(f *continuationFixture) { f.req.Instruction = "changed" }},
		{"tools", func(f *continuationFixture) {
			f.req.Tools = []contract.ModelTool{{Ref: "other", InputSchema: json.RawMessage(`{}`)}}
		}},
		{"run", func(f *continuationFixture) { f.req.RunID = "another" }},
		{"model", func(f *continuationFixture) { f.model = "another" }},
		{"endpoint", func(f *continuationFixture) { f.client.endpoint = "https://other.invalid/v1/messages" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			f := continuationFixture{client: *c, req: req, model: "native"}
			f.req.Messages = append([]contract.Message(nil), req.Messages...)
			change.edit(&f)
			if _, err := f.client.encode(f.model, f.req); !errors.Is(err, contract.ErrModelContinuationChanged) {
				t.Fatalf("changed prefix error = %v", err)
			}
		})
	}
}

type continuationFixture struct {
	client Client
	req    contract.ModelRequest
	model  string
}
