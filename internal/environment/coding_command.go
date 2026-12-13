//go:build darwin || linux

package environment

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/shubolab/superagent/internal/contract"
)

const commandPreviewBytes = 8 << 10

// stdout 和 stderr 共用一条管道，原始字节只经受管 writer 计量一次。
type commandOutput struct {
	writer    contract.ArtifactWriter
	remaining uint64
	preview   []byte
	stop      func() error
	err       error
}

func (out *commandOutput) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) && out.remaining != 0 {
		size := min(uint64(len(p)-written), out.remaining, contract.ArtifactMaxBlockBytes)
		block := p[written : written+int(size)]
		n, err := out.writer.Write(block)
		out.preview = append(out.preview, block[:min(n, commandPreviewBytes-len(out.preview))]...)
		out.remaining -= uint64(n)
		written += n
		if err == nil && n != len(block) {
			err = io.ErrShortWrite
		}
		if err != nil {
			out.err = err
			break
		}
	}
	if written < len(p) && out.err == nil {
		out.err = contract.ErrArtifactOutputLimit
	}
	if out.err != nil {
		_ = out.stop()
	}
	return written, out.err
}

func (c *codingCall) command(argv []string) (string, []contract.ArtifactRef, error) {
	cfg := c.workspace.cfg
	detail := fmt.Sprintf("%s\n工作目录 %q\n以本机用户权限执行，无沙箱。命令和输出会进入历史，可能发送给模型。", FormatArgv(argv), cfg.Root)
	// 启动进程前先确认计量通道可用，拒绝审批时由运行器释放空预留。
	writer, err := contract.OpenToolArtifact(c.ctx, c.req)
	if err != nil {
		return "", nil, err
	}
	defer writer.Close()
	output := commandOutput{writer: writer, remaining: c.req.Limits.MaxRawOutputBytes}
	// 显式提供非 nil 的环境，即使白名单内没有值也不继承宿主的凭据。
	env := []string{}
	for _, name := range []string{"PATH", "HOME", "LANG", "TMPDIR", "GOROOT", "GOPATH", "GOCACHE", "GOMODCACHE", "GOTOOLCHAIN"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}

	var cmd *exec.Cmd
	var ctx context.Context
	var cancel context.CancelFunc
	var started time.Time
	if err := c.requireApproval(detail); err != nil {
		return "", nil, err
	}
	err = c.publish(func() error {
		started = time.Now()
		ctx, cancel = context.WithTimeout(c.ctx, cfg.CommandTimeout)
		cmd = exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir, cmd.Env = cfg.Root, env
		cmd.Stdout, cmd.Stderr = &output, &output
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		output.stop = cmd.Cancel
		cmd.WaitDelay = time.Second
		return cmd.Start()
	})
	if cancel != nil {
		defer cancel()
	}
	if cmd == nil || cmd.Process == nil {
		if err == nil {
			err = contract.ErrAccessDenied
		}
		return "", nil, err
	}
	// 发布后即使授权调用本身返回错误，也要收回已经启动的进程。
	if err != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	elapsed := time.Since(started)
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		_ = cmd.Cancel()
	}
	if err == nil {
		if output.err != nil {
			err = output.err
		} else if waitErr != nil {
			err = errors.Join(ctx.Err(), waitErr)
		}
	}
	header := fmt.Sprintf("exit=%d elapsed=%s", cmd.ProcessState.ExitCode(), elapsed.Round(time.Millisecond))
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		header += " 命令超时"
	case errors.Is(err, context.Canceled):
		header += " 命令已取消"
	case errors.Is(err, contract.ErrArtifactOutputLimit):
		header += fmt.Sprintf("\n输出超过限额，已截断至前 %d 字节并请求停止命令。", c.req.Limits.MaxRawOutputBytes-output.remaining)
	}

	// 恢复时只有已封存的引用能证明实际用量。短输出和空输出也需保留引用。
	ref, saveErr := writer.Complete()
	var refs []contract.ArtifactRef
	if saveErr != nil {
		header += "\n输出产物保存失败，仅保留预览。"
		err = errors.Join(err, saveErr)
	} else {
		refs = []contract.ArtifactRef{ref}
		if ref.SizeBytes > commandPreviewBytes {
			header += fmt.Sprintf("\n仅预览前 %d 字节，完整捕获内容见输出产物。", commandPreviewBytes)
		}
	}
	return header + "\n" + clipUTF8(string(output.preview), commandPreviewBytes), refs, err
}
