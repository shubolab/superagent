# 终端验收稳定性

## 当前交互复验

- 输入补全和历史搜索只回填草稿。`Ctrl+R` 面板内按 `Ctrl+S` 切换搜索范围。
  `@` 查询返回时须核对原会话和当前输入，不应用迟到的候选。
- `Shift+Tab` 切换当前会话的权限。审批初始选中首项“是”，按 `Enter` 允许，按 `Esc` 拒绝。
  批量审批只执行勾选项。缩小窗口或改变折行后，未显示完整的请求不能获准。
- 普通权限循环不能进入 Bypass。`/bypass` 或当前会话审批框内的 `Shift+Tab` 需显示完整警告并按 `Y` 确认。
  `--dangerously-skip-permissions` 仅作用于启动选中的编程会话。退出后恢复手动审批，新会话和正常重启不继承授权。
- 编程模式下的 `!` 命令走原工具审批与回执流程。本轮远程模型请求为零，命令和结果进入会话历史，后续模型请求可能携带这些内容。

```sh
go test -count=1 -run '^(TestInput|TestMention|TestApproval|TestBypass|TestTranscript|TestToolBatch|TestOutputReader|TestShell|TestCodingCommandBatchApproval)' ./internal/tui ./cmd/superagent
```

## 定位（2026-12-02）

环境：darwin/amd64，Go 1.27.4，真实供应商开关均为 `0`。

- 基线 `5b40fcc`：两个终端包单独运行通过；`go test -count=1 -json ./...` 在首个 `[计划]    笔记` 帧处于 8 秒超时，输出为空，其余包通过。
- 对超时子进程执行 `sample <pid> 1 10`：驻留内存 16 KB，主线程停在 `_dyld_start + 0`，`ps` 的 CPU 时间始终为 `0:00.00`。第二次启动同一 CLI 文件也采到相同状态。
- 证据将阻塞定位到进入 Go 之前的系统装载阶段；未进一步区分装载服务内部原因。

验收统一复用已经运行的测试可执行文件。普通子进程直接调用生产 `main`，保留参数、信号和退出码行为；故障子进程继续在原持久化边界注入暂停。这样也让普通命令在 `-race` 时使用已插桩的实现。帧等待仍为 8 秒，失败诊断补充 PID、帧数、context 状态与转义后的最新终端输出。

## 复验

```sh
export PATH=/tmp/superagent-audit-toolchain/go/bin:$PATH
export GOTOOLCHAIN=local
export SUPERAGENT_ANTHROPIC_LIVE=0 SUPERAGENT_ANTHROPIC_EVAL=0
go test -count=2 -run '^TestSearchAcceptance/(1-command-workspace|signal-exit|5-recover-receipt)$' ./cmd/superagent
go test -race -count=2 -run '^TestSearchAcceptance/(1-command-workspace|signal-exit|5-recover-receipt)$' ./cmd/superagent
go test -race -count=1 -coverprofile=/tmp/superagent-tui-focused-coverage.out -run '^TestSearchAcceptance/1-command-workspace$' ./cmd/superagent
go test -count=3 ./cmd/superagent ./internal/tui
go test -race -count=2 ./cmd/superagent ./internal/tui
go vet ./cmd/superagent ./internal/tui
```

定向普通与 race 各两轮通过，包含首帧、SIGTERM 队列撤回和回执恢复。首场景的 race + coverage 复验通过，命令包覆盖率为 82.5%，生产 `main`、`run` 均为 100%。两个完整终端包普通三轮、race 两轮及 `go vet` 均通过，无竞态报告。
