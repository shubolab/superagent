//go:build darwin || linux

package environment

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shubolab/superagent/internal/contract"
)

func testCommandCall(t *testing.T) *codingCall {
	t.Helper()
	cfg := CodingConfig{
		Root: t.TempDir(), CommandTimeout: 10 * time.Second,
		Approve: func(context.Context, contract.RunID, contract.CallID, contract.ToolRef, string) bool { return true },
	}
	c := &codingCall{
		workspace: &codingWorkspace{Local: &Local{}, cfg: cfg}, grant: &grant{},
		req: contract.ToolRequest{Tool: "command", RunID: "run", CallID: "call", Limits: contract.ToolLimits{MaxRawOutputBytes: 1 << 20}},
	}
	c.ctx = contract.WithWorkspacePublisher(t.Context(), func(context.Context, contract.ToolRequest, string, []byte) error {
		return c.grant.publish()
	})
	c.ctx = contract.WithArtifactOpener(c.ctx, func(context.Context, contract.ToolRequest) (contract.ArtifactWriter, error) {
		return &commandArtifact{}, nil
	})
	return c
}

func TestCodingCommandApprovalAndEnvironment(t *testing.T) {
	c := testCommandCall(t)
	cfg := &c.workspace.cfg
	allow := false
	var approved string
	cfg.Approve = func(_ context.Context, _ contract.RunID, _ contract.CallID, _ contract.ToolRef, detail string) bool {
		approved = detail
		return allow
	}
	arg := "a b\n\x1b[0m \"quoted\" ; $HOME *"
	argv := []string{"/usr/bin/printf", "%s", arg}
	if _, _, err := c.command(argv); !errors.Is(err, errRejected) || c.grant.publish != nil {
		t.Fatalf("denied command reached dispatch: %v", err)
	}
	if !strings.Contains(approved, FormatArgv(argv)) || strings.Contains(approved, "\x1b") ||
		!strings.Contains(approved, "无沙箱") || !strings.Contains(approved, "本机用户") || !strings.Contains(approved, "模型") {
		t.Fatalf("unsafe or incomplete approval: %q", approved)
	}
	allow = true
	out, refs, err := c.command(argv)
	if err != nil || len(refs) != 1 || refs[0].SizeBytes != uint64(len(arg)) || strings.Contains(out, "输出产物") || !strings.HasPrefix(out, "exit=0 elapsed=") || !strings.HasSuffix(out, "\n"+arg) {
		t.Fatalf("literal argv: %q, %v, %v", out, refs, err)
	}
	t.Setenv("OPENAI_API_KEY", "credential-must-not-pass")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "credential-must-not-pass")
	t.Setenv("GOPROXY", "credential-must-not-pass")
	t.Setenv("LANG", "C")
	out, _, err = c.command([]string{"/usr/bin/env"})
	if err != nil || strings.Contains(out, "credential-must-not-pass") || !strings.Contains(out, "LANG=C\n") {
		t.Fatalf("unexpected child environment, err=%v", err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Root, "local.txt"), []byte("in workspace\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, _, err = c.command([]string{"/bin/cat", "local.txt", "absent.txt"})
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !strings.Contains(out, fmt.Sprintf("exit=%d ", exit.ExitCode())) ||
		!strings.Contains(out, "in workspace") || !strings.Contains(out, "absent.txt") {
		t.Fatalf("failed command lost stdout or stderr: %q, %v", out, err)
	}
}

type commandArtifact struct {
	data   bytes.Buffer
	closed bool
}

func (a *commandArtifact) Write(p []byte) (int, error) {
	if len(p) > contract.ArtifactMaxBlockBytes {
		return 0, contract.ErrArtifactOutputLimit
	}
	return a.data.Write(p)
}

func (a *commandArtifact) Complete() (contract.ArtifactRef, error) {
	return contract.ArtifactRef{ID: "output", SizeBytes: uint64(a.data.Len())}, nil
}

func (a *commandArtifact) Close() error { a.closed = true; return nil }

func TestCodingCommandOutputBounds(t *testing.T) {
	c := testCommandCall(t)
	raw := bytes.Repeat([]byte("abc\n"), (1<<18)+1)
	if err := os.WriteFile(filepath.Join(c.workspace.cfg.Root, "output"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	argv := []string{"/bin/cat", "output"}
	c.ctx = contract.WithArtifactOpener(c.ctx, func(context.Context, contract.ToolRequest) (contract.ArtifactWriter, error) {
		return nil, contract.ErrAccessDenied
	})
	out, refs, err := c.command(argv)
	if !errors.Is(err, contract.ErrAccessDenied) || len(refs) != 0 || c.grant.publish != nil {
		t.Fatalf("ran command without output meter: refs=%v err=%v", refs, err)
	}
	var artifact commandArtifact
	c.ctx = contract.WithArtifactOpener(c.ctx, func(_ context.Context, req contract.ToolRequest) (contract.ArtifactWriter, error) {
		if req.CallID != c.req.CallID || req.Limits != c.req.Limits {
			return nil, contract.ErrInvalidRequest
		}
		return &artifact, nil
	})
	out, refs, err = c.command(argv)
	if !errors.Is(err, contract.ErrArtifactOutputLimit) || len(refs) != 1 || refs[0].SizeBytes != 1<<20 || !artifact.closed || !bytes.Equal(artifact.data.Bytes(), raw[:1<<20]) {
		t.Fatalf("bounded capture = %d bytes, refs=%v, err=%v", artifact.data.Len(), refs, err)
	}
	if !strings.Contains(out, "截断至前 1048576 字节") || strings.Count(out, "abc\n") != 2048 || !strings.Contains(out, "输出产物") {
		t.Fatalf("invalid command preview: %.160q", out)
	}
	artifact = commandArtifact{}
	c.req.Limits.MaxRawOutputBytes = 8 << 10
	out, refs, err = c.command(argv)
	if !errors.Is(err, contract.ErrArtifactOutputLimit) || len(refs) != 1 || refs[0].SizeBytes != 8192 || !strings.Contains(out, "截断至前 8192 字节") || strings.Count(out, "abc\n") != 2048 {
		t.Fatalf("smaller budget: %.160q, refs=%v, err=%v", out, refs, err)
	}
}

func TestCodingCommandTimeout(t *testing.T) {
	c := testCommandCall(t)
	c.workspace.cfg.CommandTimeout = 100 * time.Millisecond
	out, refs, err := c.command([]string{"/bin/sleep", "10"})
	if len(refs) != 1 || refs[0].SizeBytes != 0 || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(out, "命令超时") || !strings.Contains(out, "exit=-1") {
		t.Fatalf("timeout = %q, %v", out, err)
	}
}

// Hold an advisory lock only in the grandchild so the test can distinguish a
// process group cancellation from closing the parent's output pipe.
func TestCodingCommandDescendant(t *testing.T) {
	if os.Args[len(os.Args)-1] != "command-descendant" {
		return
	}
	lock, err := os.Create("lock")
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	child := exec.Command("/bin/sleep", "10")
	child.ExtraFiles = []*os.File{lock}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("ready", nil, 0600); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
}

func TestCodingCommandCancelProcessGroup(t *testing.T) {
	c := testCommandCall(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	c.ctx = ctx
	result := make(chan error, 1)
	go func() {
		_, _, err := c.command([]string{exe, "-test.run=^TestCodingCommandDescendant$", "--", "command-descendant"})
		result <- err
	}()
	root := c.workspace.cfg.Root
	for {
		if _, err := os.Stat(filepath.Join(root, "ready")); err == nil {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("helper exited before spawning descendant: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	lock, err := os.Open(filepath.Join(root, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			t.Fatalf("child retained lock after cancellation: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
