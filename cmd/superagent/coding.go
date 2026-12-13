package main

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	sdk "github.com/shubolab/superagent"
	"github.com/shubolab/superagent/internal/environment"
	"github.com/shubolab/superagent/internal/tui"
)

func codingConfig(ctx context.Context, timeout time.Duration, requests chan<- tui.Approval) *sdk.CodingConfig {
	reads := environment.DefaultReadOptions()
	cfg := &sdk.CodingConfig{
		CommandTimeout: timeout, Preview: true,
		MaxConcurrentReads: reads.MaxConcurrentReads, MaxQueuedReads: reads.MaxQueuedReads,
	}
	ask := func(runCtx context.Context, request tui.Approval) bool {
		reply := make(chan bool, 1)
		done := make(chan struct{})
		defer close(done)
		request.Workspace = fmt.Sprintf("%q", cfg.Root)
		request.Reply, request.Done = reply, done
		select {
		case requests <- request:
		case <-runCtx.Done():
			return false
		case <-ctx.Done():
			return false
		}
		select {
		case allow := <-reply:
			return allow
		case <-runCtx.Done():
			return false
		case <-ctx.Done():
			return false
		}
	}
	cfg.Approve = func(runCtx context.Context, run sdk.RunID, call sdk.CallID, tool sdk.ToolRef, detail string) bool {
		return ask(runCtx, tui.Approval{
			RunID: run, CallID: call, Tool: tool, Detail: detail,
			EditLines: environment.EditApprovalLines(runCtx),
		})
	}
	cfg.ApproveCommands = func(runCtx context.Context, run sdk.RunID, commands [][]string) []bool {
		request := tui.Approval{RunID: run, Tool: "command", Detail: "以本机用户权限依次执行，无沙箱。输出会发送给模型。"}
		request.CommandTools = environment.ApprovalTools(runCtx)
		for _, argv := range commands {
			request.Commands = append(request.Commands, environment.FormatArgv(argv))
			request.Selected = append(request.Selected, true)
		}
		if !ask(runCtx, request) {
			return nil
		}
		return request.Selected
	}
	return cfg
}

func enableCoding(directory string, cfg *sdk.MeshConfig, runner *sdk.RunnerConfig, req *sdk.StartRequest) error {
	store, err := sdk.NewLocalRetainedArtifactStore(sdk.LocalArtifactConfig{
		Directory: filepath.Join(directory, "artifacts"), MaxArtifactBytes: 1 << 20, MaxStoredBytes: 128 << 20,
		MaxArtifacts: 512, MaxPageBytes: 32 << 10, Retention: 7 * 24 * time.Hour,
	})
	if err != nil {
		return err
	}
	cfg.LocalArtifacts = store
	runner.Recovery.Takeover = &sdk.TakeoverConfig{LeaseDuration: 10 * time.Second}
	runner.ResultRetention = 24 * time.Hour
	req.Takeover = true
	req.Instruction = "在用户指定的可信项目内完成编程任务。优先使用内置只读工具定位和读取相关代码。只运行任务所需的命令，不做无关的环境探测。执行命令前简短说明目的，互相独立的命令尽量在同一回复中提出。用内置 git_diff 核对差异，确需查看工作区状态时使用 git_status。修改已有文件使用 read 返回的 sha256。尊重审批拒绝，不绕过工具限制。根据任务运行验证并说明实际结果和未验证项。"
	return nil
}
