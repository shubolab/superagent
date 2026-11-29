package anthropic

import (
	"encoding/json"
	"unicode/utf8"

	"github.com/shubolab/superagent/internal/contract"
)

// The layout preserves block order without storing text and tool arguments twice.
type replayPart struct {
	Kind  string `json:"kind"`
	End   int    `json:"end,omitempty"`
	Block *block `json:"block,omitempty"`
}

func (c *Client) continuationBinding(id contract.RunID, prefix []byte) string {
	return contract.InputDigest(c.endpoint, string(id), prefix)
}

func replayBlocks(data json.RawMessage, text string, calls []block) ([]block, error) {
	invalid := contract.ErrModelResponseProtocol
	var layout []replayPart
	if err := json.Unmarshal(data, &layout); err != nil || len(layout) == 0 || len(layout) > maxBlocks || len(calls) == 0 {
		return nil, invalid
	}
	blocks := make([]block, 0, len(layout))
	start, tool := 0, 0
	for _, part := range layout {
		switch part.Kind {
		case "text":
			if part.Block != nil || part.End < start || part.End > len(text) || !utf8.ValidString(text[start:part.End]) {
				return nil, invalid
			}
			blocks = append(blocks, block{Type: "text", Text: text[start:part.End]})
			start = part.End
		case "tool_use":
			if part.Block != nil || tool == len(calls) {
				return nil, invalid
			}
			blocks = append(blocks, calls[tool])
			tool++
		case "thinking", "redacted_thinking":
			if part.Block == nil || part.Block.Type != part.Kind || !replayableThinking(part.Block) {
				return nil, invalid
			}
			blocks = append(blocks, *part.Block)
		default:
			return nil, invalid
		}
	}
	if start != len(text) || tool != len(calls) {
		return nil, invalid
	}
	return blocks, nil
}

func replayableThinking(b *block) bool {
	return (b.Type == "thinking" && b.Thinking != nil && b.Signature != "") || (b.Type == "redacted_thinking" && b.Data != "")
}
