//go:build darwin || linux

package environment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/shubolab/superagent/internal/contract"
)

func TestCodingArgumentBoundaries(t *testing.T) {
	hash := contract.HashBytes([]byte("test"))
	for _, tc := range []struct {
		tool  contract.ToolRef
		input string
	}{
		{"read", `{"path":"../a"}`},
		{"list", `{"path":"private/.secret"}`},
		{"read", `{"path":"a","start":null}`},
		{"read", `{"path":"a","limit":401}`},
		{"create", `{"path":"a","content":"hello","Path":"b"}`},
		{"create", `{"path":"a","content":"hello","path":"b"}`},
		{"command", `{"argv":["a",null]}`},
		{"command", `{"argv":["a"],"env":["secret"]}`},
		{"git_status", `{"argv":["foo"]}`},
		{"edit", `{"path":"a","sha256":"bad","old":"x","new":"y"}`},
		{"patch", fmt.Sprintf(`{"path":"a","sha256":%q,"edits":[{"old":"x"}]}`, hash)},
		{"patch", fmt.Sprintf(`{"path":"a","sha256":%q,"edits":[{"old":"x","new":"y","new":"z"}]}`, hash)},
		{"grep", `{"path":".","pattern":""}`},
	} {
		if _, err := parseCoding(tc.tool, json.RawMessage(tc.input)); err == nil {
			t.Errorf("%s accepted %s", tc.tool, tc.input)
		}
	}
}

func codingFixture(t *testing.T) *codingCall {
	t.Helper()
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dir.Close() })
	return &codingCall{ctx: t.Context(), req: contract.ToolRequest{Limits: contract.ToolLimits{MaxScanBytes: 1 << 20}}, grant: &grant{root: dir}, workspace: &codingWorkspace{Local: &Local{}}}
}

func TestCodingPageAndCoverage(t *testing.T) {
	c := codingFixture(t)
	data := strings.Repeat("测", 4000) + "done\nsecond line"
	if err := c.grant.root.WriteFile("one.txt", []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	body, err := c.read(codingArgs{Path: "one.txt", Start: 1, Limit: 1})
	_, next, found := strings.Cut(body, "继续读取 start=1 offset=")
	var offset int
	if _, parseErr := fmt.Sscan(next, &offset); !found || parseErr != nil || err != nil || !utf8.ValidString(body) {
		t.Fatalf("first page: %v %v", err, parseErr)
	}
	second, err := c.read(codingArgs{Path: "one.txt", Start: 1, Limit: 1, Offset: offset})
	if err != nil || !strings.Contains(second, "done\n继续读取 start=2") || !utf8.ValidString(second) {
		t.Fatal(second, err)
	}
	if err := c.grant.root.WriteFile("two.txt", []byte("done"), 0600); err != nil {
		t.Fatal(err)
	}
	c.req.Tool = "grep"
	matches, err := c.search(codingArgs{Path: ".", Pattern: "done", Limit: 1, Offset: 1})
	if err != nil || !strings.Contains(matches, "two.txt:1: done") || strings.Contains(matches, "one.txt") {
		t.Fatal(matches, err)
	}
	c.req.Limits.MaxScanBytes = c.grant.scanned.Load() + 128
	partial, err := c.search(codingArgs{Path: ".", Pattern: "done", Limit: 1})
	if !errors.Is(err, contract.ErrReadLimit) || !strings.Contains(partial, "部分结果") || c.grant.scanned.Load() > c.req.Limits.MaxScanBytes {
		t.Fatal(partial, err)
	}
}

func TestCodingPatchFailsBeforePublication(t *testing.T) {
	c := codingFixture(t)
	c.req.Tool = "patch"
	const initial = "alpha beta gamma"
	if err := c.grant.root.WriteFile("src", []byte(initial), 0750); err != nil {
		t.Fatal(err)
	}
	args := codingArgs{Path: "src", SHA256: contract.HashBytes([]byte(initial)), Edits: []replacement{{"alpha", "hello"}, {"missing", "world"}}}
	c.workspace.cfg.Approve = func(context.Context, contract.RunID, contract.CallID, contract.ToolRef, string) bool {
		t.Fatal("invalid patch reached approval")
		return true
	}
	if _, err := c.change(args); err == nil {
		t.Fatal("accepted invalid second hunk")
	}
	if data, err := c.grant.root.ReadFile("src"); err != nil || string(data) != initial {
		t.Fatal(string(data), err)
	}
	c.workspace.cfg.Approve = nil
	args.Edits = args.Edits[:1]
	if _, err := c.change(args); !errors.Is(err, errRejected) {
		t.Fatal(err)
	}
}

func TestCodingConcurrentEditsKeepOneVersion(t *testing.T) {
	first := codingFixture(t)
	root := first.grant.root
	if err := root.WriteFile("test.go", []byte("one"), 0700); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{}, 2)
	release := make(chan struct{})
	done := make(chan error, 2)
	first.workspace.cfg.Approve = func(context.Context, contract.RunID, contract.CallID, contract.ToolRef, string) bool {
		ready <- struct{}{}
		<-release
		return true
	}
	first.workspace.cfg.Root = root.Name()
	for _, next := range []string{"two", "three"} {
		c := &codingCall{workspace: first.workspace, grant: &grant{root: root}, req: first.req}
		c.req.Tool = "edit"
		c.ctx = contract.WithWorkspacePublisher(t.Context(), func(context.Context, contract.ToolRequest, string, []byte) error { return c.grant.publish() })
		go func() {
			_, err := c.change(codingArgs{Path: "test.go", SHA256: contract.HashBytes([]byte("one")), Edits: []replacement{{"one", next}}})
			done <- err
		}()
	}
	for range 2 {
		select {
		case <-ready:
		case err := <-done:
			close(release)
			t.Fatalf("did not reach approval: %v", err)
		}
	}
	close(release)
	a, b := <-done, <-done
	if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), errChanged) {
		t.Fatalf("expected one accepted edit: %v / %v", a, b)
	}
	content, err := root.ReadFile("test.go")
	if err != nil || string(content) != "two" && string(content) != "three" {
		t.Fatal(string(content), err)
	}
	info, err := root.Stat("test.go")
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatal(info, err)
	}
}

func TestCodingCancelWhileWaitingForDirectory(t *testing.T) {
	c := codingFixture(t)
	c.req.Tool = "create"
	dir, err := c.grant.root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err = lockDirectory(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	c.workspace.cfg.Approve = func(context.Context, contract.RunID, contract.CallID, contract.ToolRef, string) bool {
		return true
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	c.ctx = contract.WithWorkspacePublisher(ctx, func(context.Context, contract.ToolRequest, string, []byte) error {
		t.Fatal("entered publication while another writer held the lock")
		return nil
	})
	_, err = c.change(codingArgs{Path: "not-written", Content: "new"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("directory wait: %v", err)
	}
	if _, err = c.grant.root.Stat("not-written"); !os.IsNotExist(err) {
		t.Fatalf("cancelled write created a file: %v", err)
	}
}
