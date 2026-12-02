package anthropic

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
)

// These fixtures exercise the wire parser, without an HTTP client or provider.
func textStreamFixture(text string, chunk int) string {
	var wire strings.Builder
	wire.WriteString(sseFrame("message_start", `,"message":{"type":"message","role":"assistant","content":[]}`))
	wire.WriteString(sseFrame("content_block_start", `,"index":0,"content_block":{"type":"text","text":""}`))
	for len(text) > 0 {
		n := min(chunk, len(text))
		encoded, _ := json.Marshal(text[:n])
		wire.WriteString(sseFrame("content_block_delta", `,"index":0,"delta":{"type":"text_delta","text":`+string(encoded)+`}`))
		text = text[n:]
	}
	wire.WriteString(sseFrame("content_block_stop", `,"index":0`))
	wire.WriteString(sseFrame("message_delta", `,"delta":{"stop_reason":"end_turn"}`))
	wire.WriteString(sseFrame("message_stop", ""))
	return wire.String()
}

func toolStreamFixture(arguments string) string {
	encoded, _ := json.Marshal(arguments)
	return sseFrame("message_start", `,"message":{"type":"message","role":"assistant","content":[]}`) +
		sseFrame("content_block_start", `,"index":0,"content_block":{"type":"tool_use","id":"fixture","name":"search","input":null}`) +
		sseFrame("content_block_delta", `,"index":0,"delta":{"type":"input_json_delta","partial_json":`+string(encoded)+`}`) +
		sseFrame("content_block_stop", `,"index":0`) +
		sseFrame("message_delta", `,"delta":{"stop_reason":"tool_use"}`) + sseFrame("message_stop", "")
}

type fragmentReader struct {
	io.Reader
	size int
}

func (r fragmentReader) Read(p []byte) (int, error) { return r.Reader.Read(p[:min(len(p), r.size)]) }

// recvFuzzReply bounds the number of visible events as well as checking the
// accepted reply independently of the parser's internal state transitions.
func recvFuzzReply(t *testing.T, wire []byte, limit uint64, fragment int, discard bool) (*contract.ModelReply, error) {
	t.Helper()
	s := newStream(io.NopCloser(fragmentReader{bytes.NewReader(wire), fragment}), contract.ModelRequest{MaxOutputBytes: limit}, discard)
	defer s.Close()
	var preview strings.Builder
	for n := 0; n <= len(wire)+1; n++ {
		publicLeft, privateLeft := s.bytesLeft, s.thinkingLeft
		event, err := s.Recv()
		if s.bytesLeft > publicLeft || s.thinkingLeft > privateLeft {
			t.Fatal("byte budget wrapped around")
		}
		if err != nil {
			if event.Kind != "" || event.TextDelta != "" || event.Reply != nil || errors.Is(err, io.EOF) {
				t.Fatalf("incomplete response returned event %q or clean EOF: %v", event.Kind, err)
			}
			return nil, err
		}
		switch event.Kind {
		case contract.ModelTextDelta:
			if event.TextDelta == "" || event.Reply != nil {
				t.Fatal("invalid text event")
			}
			preview.WriteString(event.TextDelta)
			if uint64(preview.Len()) > limit {
				t.Fatal("preview exceeded output budget")
			}
		case contract.ModelCompleted:
			reply := event.Reply
			if reply == nil || reply.Text != preview.String() || event.TextDelta != "" {
				t.Fatal("completed reply differs from streamed text")
			}
			used := uint64(len(reply.Text))
			ids := make(map[contract.CallID]bool)
			for _, call := range reply.ToolCalls {
				var object map[string]json.RawMessage
				if ids[call.CallID] || call.CallID == "" || call.Tool == "" ||
					json.Unmarshal(call.Arguments, &object) != nil || object == nil {
					t.Fatal("completed reply has duplicate IDs or incomplete tool arguments")
				}
				ids[call.CallID] = true
				used += uint64(len(call.CallID) + len(call.Tool) + len(call.Arguments))
			}
			if reply.Continuation != nil {
				used += uint64(len(reply.Continuation.Data))
			}
			if used > limit || len(reply.ToolCalls) > maxBlocks ||
				(len(reply.ToolCalls) == 0 && reply.Finish != contract.ModelFinishStop) ||
				(len(reply.ToolCalls) != 0 && reply.Finish != contract.ModelFinishToolCalls) {
				t.Fatal("completed reply violated size or finish contract")
			}
			if next, err := s.Recv(); !errors.Is(err, io.EOF) || next.Kind != "" || next.Reply != nil {
				t.Fatal("completed stream did not end with EOF")
			}
			return reply, nil
		default:
			t.Fatalf("unexpected model event %q", event.Kind)
		}
	}
	t.Fatal("stream did not terminate within the finite input bound")
	return nil, nil
}

func FuzzStreamWire(f *testing.F) {
	thinking := sseFrame("message_start", `,"message":{"type":"message","role":"assistant","content":[]}`) +
		sseFrame("content_block_start", `,"index":0,"content_block":{"type":"thinking","thinking":"private","signature":"proof"}`) +
		sseFrame("content_block_stop", `,"index":0`) +
		sseFrame("message_delta", `,"delta":{"stop_reason":"end_turn"}`) + sseFrame("message_stop", "")
	for _, wire := range []string{
		textStreamFixture("hello", 2), toolStreamFixture(`{"query":"needle"}`), thinking,
		toolStreamFixture(`{"query":`), "", "data: {\"type\":\"message_stop\"}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_start\"}\n\n",
		"data: {\"type\":\"\xff\"}\n\n",
		strings.Replace(textStreamFixture("preview", 3), sseFrame("message_stop", ""), "", 1),
		strings.Replace(textStreamFixture("wrong index", 11), `"index":0`, `"index":4294967295`, 1),
	} {
		f.Add([]byte(wire), uint16(256), uint8(7), false)
	}
	f.Fuzz(func(t *testing.T, wire []byte, budget uint16, fragment uint8, discard bool) {
		if len(wire) > 64<<10 {
			t.Skip()
		}
		recvFuzzReply(t, wire, uint64(budget%8192)+1, int(fragment%127)+1, discard)
	})
}

func FuzzStreamCompletion(f *testing.F) {
	for _, seed := range []struct {
		payload string
		tool    bool
		budget  uint16
	}{
		{"hello", false, 5}, {"hello", false, 4}, {"", false, 0}, {"中文\n\"", false, 64},
		{`{"query":"needle"}`, true, 256}, {`{}`, true, 25}, {`{"query":`, true, 256},
		{`null`, true, 256}, {`[]`, true, 256}, {`{} {}`, true, 256},
	} {
		wire := textStreamFixture(seed.payload, len(seed.payload)+1)
		if seed.tool {
			wire = toolStreamFixture(seed.payload)
		}
		f.Add([]byte(seed.payload), seed.tool, seed.budget, uint32(len(wire)-1))
	}
	f.Fuzz(func(t *testing.T, payload []byte, tool bool, budget uint16, cut uint32) {
		if len(payload) > 4096 {
			t.Skip()
		}
		text := string(bytes.ToValidUTF8(payload, []byte("\ufffd")))
		wire := textStreamFixture(text, len(text)+1)
		cost := len(text)
		valid := true
		if tool {
			wire = toolStreamFixture(text)
			cost += len("anthropic:0:fixture") + len("search")
			var object map[string]json.RawMessage
			valid = json.Unmarshal([]byte(text), &object) == nil && object != nil
		}
		limit := uint64(budget % 8193)
		reply, err := recvFuzzReply(t, []byte(wire), limit, 13, false)
		if valid && uint64(cost) <= limit {
			if err != nil || reply == nil {
				t.Fatalf("rejected complete response within budget: %v", err)
			}
			if (!tool && reply.Text != text) || (tool && (len(reply.ToolCalls) != 1 || string(reply.ToolCalls[0].Arguments) != text)) {
				t.Fatal("accepted response changed payload")
			}
		} else if reply != nil || err == nil {
			t.Fatal("accepted invalid arguments or output beyond the budget")
		}
		// Every strict prefix lacks the final complete message_stop frame.
		prefix := wire[:int(cut%uint32(len(wire)))]
		if reply, err := recvFuzzReply(t, []byte(prefix), limit, 3, false); reply != nil || err == nil {
			t.Fatalf("accepted truncated response of %d/%d bytes", len(prefix), len(wire))
		}
	})
}

func TestStreamFrameSizeLimit(t *testing.T) {
	for _, wire := range []string{
		"data: " + strings.Repeat("x", 8192) + "\n\n",
		strings.Repeat("data: "+strings.Repeat("x", 1000)+"\n", 9) + "\n",
	} {
		if reply, err := recvFuzzReply(t, []byte(wire), 1, 127, false); reply != nil || !errors.Is(err, contract.ErrModelOutputLimit) {
			t.Fatalf("oversized frame: %v", err)
		}
	}
}
