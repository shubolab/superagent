package anthropic

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
)

func TestThinkingBlocksArePrivateAndBounded(t *testing.T) {
	start := sseFrame("message_start", `,"message":{"type":"message","role":"assistant","content":[]}`)
	block := sseFrame("content_block_start", `,"index":0,"content_block":{"type":"thinking","thinking":""}`)
	thinking := sseFrame("content_block_delta", `,"index":0,"delta":{"type":"thinking_delta","thinking":"private"}`)
	signature := sseFrame("content_block_delta", `,"index":0,"delta":{"type":"signature_delta","signature":"proof"}`)
	closeBlock := sseFrame("content_block_stop", `,"index":0`)
	finish := sseFrame("message_delta", `,"delta":{"stop_reason":"end_turn"}`) + sseFrame("message_stop", "")
	text := sseFrame("content_block_start", `,"index":1,"content_block":{"type":"text","text":"ready"}`) +
		sseFrame("content_block_stop", `,"index":1`)
	for _, tc := range []struct {
		name, frames string
		allow        bool
		limit        uint64
		wantErr      error
	}{
		{"native signature only", start + block + signature + closeBlock + text + finish, false, 128, nil},
		{"wrong index", start + block + sseFrame("content_block_delta", `,"index":2,"delta":{"type":"thinking_delta","thinking":"private"}`), true, 128, contract.ErrModelResponseProtocol},
		{"incomplete block", start + block + finish, true, 128, contract.ErrModelResponseProtocol},
		{"truncated frame", start + block + thinking, true, 128, contract.ErrModelResponseTruncated},
		{"cumulative private output", start + block + thinking + signature + closeBlock + finish, true, 11, contract.ErrModelOutputLimit},
		{"native private output remains bounded", start + block + thinking + signature + closeBlock + finish, false, 11, contract.ErrModelOutputLimit},
		{"independent exact limit", start + block + thinking + signature + closeBlock + text + finish, true, 12, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := newStream(io.NopCloser(strings.NewReader(tc.frames)), contract.ModelRequest{MaxOutputBytes: tc.limit}, tc.allow)
			defer stream.Close()
			event, err := stream.Recv()
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || event.Kind != "" {
					t.Fatalf("event kind %q, error %v, want %v", event.Kind, err, tc.wantErr)
				}
				return
			}
			if err != nil || event.Kind != contract.ModelTextDelta || event.TextDelta != "ready" {
				t.Fatalf("thinking leaked into first event: %+v, %v", event, err)
			}
			event, err = stream.Recv()
			if err != nil || event.Kind != contract.ModelCompleted || event.Reply.Text != "ready" || event.Reply.Continuation != nil {
				t.Fatalf("wrong accepted reply: %+v, %v", event, err)
			}
		})
	}
}

func TestStreamTerminationsHaveDistinctOutcomes(t *testing.T) {
	start := sseFrame("message_start", `,"message":{"type":"message","role":"assistant","content":[]}`)
	text := sseFrame("content_block_start", `,"index":0,"content_block":{"type":"text","text":"visible"}`) +
		sseFrame("content_block_stop", `,"index":0`)
	for _, test := range []struct {
		reason string
		want   error
	}{
		{"stop_sequence", nil},
		{"max_tokens", contract.ErrModelResponseTruncated},
		{"model_context_window_exceeded", contract.ErrModelContextOverflow},
		{"refusal", contract.ErrModelRefused},
		{"pause_turn", contract.ErrModelPaused},
		{"unknown_finish", contract.ErrModelResponseProtocol},
	} {
		t.Run(test.reason, func(t *testing.T) {
			frames := start + text + sseFrame("message_delta", fmt.Sprintf(`,"delta":{"stop_reason":%q}`, test.reason)) + sseFrame("message_stop", "")
			stream := newStream(io.NopCloser(strings.NewReader(frames)), contract.ModelRequest{MaxOutputBytes: 256}, false)
			defer stream.Close()
			preview, err := stream.Recv()
			if err != nil || preview.Kind != contract.ModelTextDelta {
				t.Fatalf("preview = %v, %v", preview, err)
			}
			final, err := stream.Recv()
			if !errors.Is(err, test.want) || (test.want == nil && final.Kind != contract.ModelCompleted) || (test.want != nil && final.Kind != "") {
				t.Fatalf("terminal = %v, %v; want error %v", final.Kind, err, test.want)
			}
		})
	}
}

func TestToolInputPlaceholderRequiresCompleteObject(t *testing.T) {
	start := sseFrame("message_start", `,"message":{"type":"message","role":"assistant","content":[]}`)
	end := sseFrame("content_block_stop", `,"index":0`) + sseFrame("message_delta", `,"delta":{"stop_reason":"tool_use"}`) + sseFrame("message_stop", "")
	for _, test := range []struct {
		name, input, delta string
		valid              bool
	}{
		{"null with object", `,"input":null`, `{"query":"needle"}`, true},
		{"missing with object", ``, `{"query":"needle"}`, true},
		{"static empty object", `,"input":{}`, ``, true},
		{"null without delta", `,"input":null`, ``, false},
		{"missing with incomplete delta", ``, `{"query":`, false},
		{"array placeholder", `,"input":[]`, `{}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			block := sseFrame("content_block_start", `,"index":0,"content_block":{"type":"tool_use","id":"fixture","name":"search"`+test.input+`}`)
			if test.delta != "" {
				block += sseFrame("content_block_delta", fmt.Sprintf(`,"index":0,"delta":{"type":"input_json_delta","partial_json":%q}`, test.delta))
			}
			stream := newStream(io.NopCloser(strings.NewReader(start+block+end)), contract.ModelRequest{MaxOutputBytes: 256}, false)
			defer stream.Close()
			event, err := stream.Recv()
			if test.valid {
				want := test.delta
				if want == "" {
					want = `{}`
				}
				if err != nil || event.Kind != contract.ModelCompleted || len(event.Reply.ToolCalls) != 1 ||
					string(event.Reply.ToolCalls[0].Arguments) != want {
					t.Fatalf("completed tool = %+v, %v", event.Reply, err)
				}
			} else if !errors.Is(err, contract.ErrModelResponseProtocol) || event.Kind != "" {
				t.Fatalf("accepted invalid tool arguments: %+v, %v", event, err)
			}
		})
	}
}

func sseFrame(name, fields string) string {
	return fmt.Sprintf("event: %s\ndata: {\"type\":%q%s}\n\n", name, name, fields)
}
