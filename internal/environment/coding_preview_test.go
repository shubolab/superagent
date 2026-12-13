package environment

import (
	"fmt"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/shubolab/superagent/internal/contract"
)

func TestCodingPreview(t *testing.T) {
	hash := contract.HashBytes([]byte("private"))
	for _, tc := range []struct {
		tool                          contract.ToolRef
		raw, content, target, preview string
	}{
		{"read", `{"path":"main.go"}`, "sha256=" + hash + " bytes=7\n1 | private\n继续读取 start=2", "main.go", "读取 1 行"},
		{"create", `{"path":"main.go","content":"private"}`, "写入 main.go · sha256=" + hash + "\n+ private", "main.go", "写入 7 字节"},
		{"edit", fmt.Sprintf(`{"path":"main.go","old":"private","new":"secret","sha256":%q}`, hash), "写入 main.go · sha256=" + hash + "\n- private\n+ secret", "main.go", "替换 1 处"},
		{"patch", fmt.Sprintf(`{"path":"main.go","edits":[{"old":"private","new":"private"}],"sha256":%q}`, hash), "内容没有变化", "main.go", "内容没有变化"},
		{"list", `{"path":"src"}`, "private\n继续查询 offset=1\n跳过 1 个不可读、非文本或特殊条目\n", "src", "返回 1 条"},
		{"glob", `{"path":".","pattern":"*.md"}`, "无结果", ". *.md", "无结果"},
		{"grep", `{"path":"src","pattern":"foo"}`, "main.go:1: private\nother.go:1: private\n", "src foo", "返回 2 条"},
		{"command", `{"argv":["go","test","./..."]}`, "exit=0 elapsed=1s\n\none\ntwo\nthree", "go test ./...", "exit=0 elapsed=1s\none\ntwo\nthree"},
		{"command", `{"argv":["echo","a b","","a\nb"]}`, "exit=1 elapsed=5ms\nfailed", `echo "a b" "" "a\nb"`, "exit=1 elapsed=5ms\nfailed"},
		{"command", `{"argv":["echo","private"],"env":["secret"]}`, "exit=0 elapsed=5ms\nsecret", "", ""},
		{"git_status", `{}`, "exit=0 elapsed=1s\n", ".", "exit=0 elapsed=1s"},
		{"git_diff", `{"path":"main.go"}`, "exit=0 elapsed=1s\n", "main.go", "exit=0 elapsed=1s"},
		{"custom", `{"path":"private"}`, "secret", "", ""},
	} {
		result := &contract.ToolResult{State: contract.ToolExecutionKnown, Completion: &contract.ToolCompletion{Outcome: contract.ToolSucceeded, Content: tc.content}}
		target, preview := CodingPreview(tc.tool, []byte(tc.raw), result)
		if target != tc.target || preview != tc.preview {
			t.Errorf("%s: got %q / %q, want %q / %q", tc.tool, target, preview, tc.target, tc.preview)
		}
	}
}

func TestCodingPreviewBoundsAndFailure(t *testing.T) {
	raw := []byte(`{"argv":["echo","控制\u001b\u202e` + strings.Repeat("字", 200) + `"]}`)
	result := &contract.ToolResult{State: contract.ToolExecutionKnown, Completion: &contract.ToolCompletion{Outcome: contract.ToolFailed},
		Reason: &contract.ToolReason{Code: "operation_failed", Message: "\x1b[2J\u202e\n" + strings.Repeat("字", 200)}}
	target, preview := CodingPreview("command", raw, result)
	for _, line := range []string{target, preview} {
		if len(line) > previewLineBytes || !strings.HasSuffix(line, "…") || !utf8.ValidString(line) || strings.IndexFunc(line, func(r rune) bool { return !unicode.IsPrint(r) }) != -1 {
			t.Fatalf("invalid preview: %q", line)
		}
	}
}

func TestCommandSummaryShowsGoFailureAndRetest(t *testing.T) {
	const first = "exit=1 elapsed=302ms\n"
	const failure = "--- FAIL: TestTotal (0.00s)\n    totals_test.go:14: Total([150 240 110]) = 110, want 500\nFAIL\nFAIL\texample.com/cart\t0.258s\nFAIL\n"
	want := first + "--- FAIL: TestTotal (0.00s)\ntotals_test.go:14: Total([150 240 110]) = 110, want 500\nFAIL\nFAIL example.com/cart 0.258s\nFAIL"
	if got := commandSummary(first+failure, true); got != want {
		t.Fatalf("missing failure details: %q", got)
	}
	noisy := commandSummary(first+strings.Repeat("ok package\n", 8)+failure+strings.Repeat("ok package\n", 8), true)
	if !strings.Contains(noisy, "已折叠 15 行") || !strings.Contains(noisy, "want 500") || strings.Count(noisy, "\n") != 6 {
		t.Fatalf("failure hidden: %q", noisy)
	}
	got := commandSummary("exit=0 elapsed=38ms\nok\texample.com/cart\t(cached)\n", false)
	if got != "exit=0 elapsed=38ms\nok example.com/cart (cached)" {
		t.Fatal(got)
	}
	got = commandSummary(first+strings.Repeat("价", 100)+"\x1b[2J", true)
	if !strings.Contains(got, "长行已截短") || !utf8.ValidString(got) || strings.ContainsRune(got, '\x1b') {
		t.Fatalf("unsafe long line: %q", got)
	}
}
