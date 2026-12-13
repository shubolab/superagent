//go:build darwin || linux

package environment

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
)

func TestEditApprovalLinesLocalOnly(t *testing.T) {
	const src = "package totals\n\n// Total\nfunc Total(prices []int) int {\n\ttotal := 0\n\tfor _, price := range prices {\n\t\ttotal = price\n\t}\n\treturn total\n}\n// unrelated\n"
	want := []string{
		"    4 func Total(prices []int) int {",
		"    5   total := 0",
		"    6   for _, price := range prices {",
		"-   7     total = price",
		"+   7     total += price",
		"    8   }",
		"    9   return total",
		"   10 }",
	}
	const exact = "\"totals.go\"\n@@ 第 7 行 @@\n- \"total = price\"\n+ \"total += price\"\n"
	for _, preview := range []bool{false, true} {
		c := codingFixture(t)
		c.req.Tool = "edit"
		c.workspace.cfg.Preview = preview
		c.ctx = contract.WithWorkspacePublisher(t.Context(), func(context.Context, contract.ToolRequest, string, []byte) error {
			return c.grant.publish()
		})
		c.workspace.cfg.Approve = func(ctx context.Context, _ contract.RunID, _ contract.CallID, _ contract.ToolRef, detail string) bool {
			lines := EditApprovalLines(ctx)
			if detail != exact || (preview && !slices.Equal(lines, want)) || (!preview && len(lines) != 0) {
				t.Fatalf("preview=%t, detail=%q, lines=%q", preview, detail, lines)
			}
			return true
		}
		if err := c.grant.root.WriteFile("totals.go", []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := c.change(codingArgs{Path: "totals.go", SHA256: contract.HashBytes([]byte(src)), Edits: []replacement{{"total = price", "total += price"}}})
		if err != nil || !strings.HasSuffix(got, exact) || strings.Contains(got, "return total") || EditApprovalLines(c.ctx) != nil {
			t.Fatalf("unexpected receipt or leaked context: %q %v", got, err)
		}
	}
}

func TestEditApprovalLinesBoundaries(t *testing.T) {
	for _, tc := range []struct {
		src, old, new string
		want          []string
	}{
		{"first\nold\nlast\n", "old\n", "a\nb\n", []string{"    1 first", "-   2 old", "+   2 a", "+   3 b", "    4 last"}},
		{"first\nold\nlast\n", "old\n", "", []string{"    1 first", "-   2 old", "    2 last"}},
		{"X\nY\n", "X\n", "Z", []string{"-   1 X", "-   2 Y", "+   1 ZY"}},
		{"x \nend", "x ", "\x1b[31m", []string{"-   1 \"x \"", "+   1 \"\\x1b[31m\"", "    2 end 〔末尾无换行〕"}},
		{"x\n", "x\n", "x", []string{"-   1 x", "+   1 x 〔末尾无换行〕"}},
		{"\tx\n", "\tx", "  x", nil},
		{"x" + strings.Repeat("y", pageBytes), "x", "X", nil},
	} {
		pos := strings.Index(tc.src, tc.old)
		got := editApprovalLines(tc.src, pos, 1+strings.Count(tc.src[:pos], "\n"), replacement{tc.old, tc.new})
		if !slices.Equal(got, tc.want) {
			t.Errorf("change %q -> %q produced %q, want %q", tc.old, tc.new, got, tc.want)
		}
	}
}
