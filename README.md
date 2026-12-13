# SuperAgent

SuperAgent 是可嵌入 Go 程序的 Agent 执行底座，附带独立 TUI。SDK 和 TUI 共用进程内运行器，支持流式回复、授权工具调用、预算控制和本地进程重启恢复。

## 一键安装 TUI

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/shubolab/superagent/main/scripts/install.sh)
```

支持 macOS 和 Linux 的 arm64、amd64。用 Bash 或 Zsh 执行，安装到 `~/.local/bin/superagent`，无需 `sudo`。
[安装脚本](scripts/install.sh)优先下载发布包并校验 SHA-256。没有发布包时自动从源码构建，缺少 Go 时会临时下载工具链。
若终端找不到 `superagent`，运行 `export PATH="$HOME/.local/bin:$PATH"`。

已安装 Go 1.27+ 也可以直接安装到 `GOBIN`（默认 `$GOPATH/bin`）。

```bash
go install github.com/shubolab/superagent/cmd/superagent@latest
```

[配置模型](#使用真实模型的-tui)后，在可信项目中运行 `superagent -coding -workspace .`。

## 用 Go SDK 二次开发

在已有 `go.mod` 的项目中添加依赖（Go 1.27+）。

```bash
go get github.com/shubolab/superagent@latest
```

在代码中用 `import "github.com/shubolab/superagent"` 引入 SDK。
[接入指南](docs/humanized/go-sdk.md) · [流式对话示例](examples/streaming/main.go) · [独立项目示例](tests/consumer/host_test.go)

项目开发中，公开 API 和存储格式尚未稳定。

## 在 iTerm2 中查看 Mac 配置

在编程模式下询问本机配置和 macOS 版本。SuperAgent 把 `sw_vers` 和 `sysctl` 放在同一个审批框里，确认一次后依次显示两条命令的输出，再汇总结果。

![SuperAgent 在 iTerm2 中演示命令审批、工具输出和 Mac 配置汇总](docs/humanized/assets/superagent-iterm2.gif)

本机实录，已缩短等待时间。[查看结果原图](docs/humanized/assets/superagent-iterm2.png) · [运行 TUI](#使用真实模型的-tui)

## 十分钟运行三个示例

需要 **[Go 1.27](https://go.dev/doc/install)、Darwin/macOS 或 Linux**；仓库用 Go 1.27.4 验证，可选用 `mise install` 安装。首次构建会按 `go.mod` 下载依赖。

```sh
git clone https://github.com/shubolab/superagent.git
cd superagent
go version # go1.27.x
export SUPERAGENT_ANTHROPIC_LIVE=0 SUPERAGENT_ANTHROPIC_EVAL=0
go run ./examples/streaming
go run ./examples/tools
go run ./examples/recovery
```

三个示例默认使用确定性本地模型，无需 API Key，也不读取工作区配置。工具与恢复示例只使用自己的临时目录，退出时删除。

| 示例 | 可核对的结果 |
| --- | --- |
| [流式对话](examples/streaming/main.go) | 3 个 `delta`，`Wait: Succeeded`，完整答复 `Hello, SuperAgent!` |
| [授权工具](examples/tools/main.go) | 访客在派发前被拒绝；授权搜索读到 `status=ready`；第二次工具请求触发 `tool_request_limit` |
| [进程重启恢复](examples/recovery/main.go) | 不同 PID 使用原 RunID；可信终态保存成功；模型在途中断以 `model_step_interrupted` 结束，两者均未重发模型请求 |

实现说明、预期输出与恢复边界见 [快速上手](docs/humanized/quickstart.md)。

## 当前交付边界

| 已实现 | 范围 |
| --- | --- |
| Go SDK | `Start`、`Steer`、`Observe`、`Wait`、`Cancel`，支持同一轮的多个观察者、重连和可恢复的上下文压缩 |
| 工具与预算 | 按调用者、工具和工作区授权。支持只读搜索、编程工具、单次与批量审批、会话内授权和执行预算 |
| 会话与调度 | 本地历史按轮提交，同一会话串行，独立会话按 `parallel` 并发，超额时排队 |
| 本地恢复 | 原 RunID、检查点、可信终态和工具回执；受原截止时间、绑定和结果保留期约束。模型在途不能安全重发时明确失败，工具效果不明时保留不明结局 |
| 适配器与传输 | Anthropic Messages / 兼容网关；mTLS 远程工具。本地运行器、文件环境和持久化目前面向 Darwin/Linux |

沙箱、远程运行器与通用远程执行环境尚无内置实现。本地状态采用当前开发期格式（会话历史为 `.session.jsonl`，另有索引、检查点及回执），不承诺旧格式兼容或自动迁移。升级前保留需要的状态，并核对格式；示例状态可以直接重建。

## 使用真实模型的 TUI

将 `ANTHROPIC_MODEL` 设为模型 ID，配置 `ANTHROPIC_API_KEY` 或 `ANTHROPIC_AUTH_TOKEN`。兼容网关可设 `ANTHROPIC_BASE_URL`。

```sh
superagent
# 仅在可信项目中启用编程模式，命令会以本机账户权限执行
superagent -coding -workspace .
```

从仓库源码开发时，用 `go run ./cmd/superagent` 直接运行，或用 `go install ./cmd/superagent` 安装当前检出版本。
[用户配置文件](docs/humanized/configuration.md)只需写要改的项，如 `context_tokens: 500000`。输入 `/config` 查看生效值，或执行 `superagent -coding -show-config` 检查配置。
单独传 `-workspace` 只启用单文件搜索。
增加 `-coding` 后可浏览和修改文件，用 `@` 补全工作区路径，用 `!go test ./...` 提交本机命令。
**命令没有沙箱，审批默认选中“是”。** 核对操作后按 `Enter` 允许，按 `Esc` 拒绝。
用 `Shift+Tab` 在手动审批、自动接受编辑和只读计划模式之间切换。
仅在可信项目中，输入 `/bypass` 回车，再按 `Y` 让当前会话免审批。按 `Shift+Tab` 恢复手动审批。
也可在 `-coding -workspace .` 后加 `--dangerously-skip-permissions` 直接以 [Bypass 模式](docs/humanized/tui.md#bypass-免审批) 启动。
单条测试命令审批时，可按 `Tab` 勾选本轮内置 Git 状态与差异检查各一次，再按 `2` 允许本会话重复运行完全相同的测试命令。
`!` 这一轮不调用远程模型，但命令和结果会进入会话历史，后续对话可能将它们发给所选模型。

空输入框按 `?` 查看快捷键，输入 `/` 打开命令菜单，`/resume` 恢复历史会话。
运行时按 `Enter` 排到下一轮，按 `Ctrl+Enter` 补充本轮要求。
`Ctrl+R` 搜索并回填输入，`Ctrl+O` 查看工具详情，`/output` 查看已保存的命令输出。
空输入框连按两次 `Ctrl+D` 退出。
详见 [终端操作与预算](docs/humanized/tui.md)。

默认回传同一工具轮的签名思考块。仅对支持省略这些块的网关使用 `-discard-thinking`；恢复在途 Run 需要原模型、端点和适配模式。[协议兼容性](docs/specs/anthropic-compatibility.md)

[Go SDK](docs/humanized/go-sdk.md) · [宿主装配](docs/humanized/go-sdk-assembly.md) · [架构](docs/humanized/architecture.md) · [公开 API 验收](tests/sdk) · [详细契约](docs/specs/go-sdk-contract.md)

库入口为 `github.com/shubolab/superagent`；共享组件契约在 [contract](contract)，实现可经 [model](model)、[mesh](mesh)、[runner](runner)、[schedule](schedule)、[session.Store](session/store.go) 定制。源码验证使用 `go test ./...`（或 `mise exec -- go test ./...`）。

## 宿主运行策略

| 能力 | 宿主接入 | 边界 |
| --- | --- | --- |
| 生命周期元数据 | `RunnerConfig.RunHook`；[观测接入](docs/humanized/observability.md) | 独立于 `Observe`；有界异步通知，不含消息正文；通知可能丢弃 |
| 有限模型重试 | `RunnerConfig.ModelRetry`；[重试策略](docs/humanized/model-retry.md) | 默认关闭；只重试建流前的明确限流/过载；每次计入原预算 |
| 模型与网关 | [兼容范围](docs/humanized/model-compatibility.md) | 内置 Anthropic Messages；新网关需逐项验收 |

```sh
go run ./examples/observability
go run ./examples/retry
```

两个示例使用离线模型。并发、容量与真实进程恢复的测量范围及复跑命令见 [可靠性基线](docs/specs/runtime-reliability-baseline.md)。

## 接入与诊断验收

| 入口 | 用途 | 范围 |
| --- | --- | --- |
| [独立模块接入](docs/humanized/external-consumer.md) | 使用独立 Go 模块消费公开 SDK | 本地源码依赖；已接入普通、race 和 vet 门禁 |
| [资源压力与剖析](docs/humanized/resource-soak.md) | 有界并发负载、heap/alloc profile 和状态文件统计 | 默认离线小规模运行；长期增长需保留多次样本分析 |
| [模型协议探测](docs/humanized/model-conformance.md) | 输出文本流、用量和客户端工具能力报告 | 默认使用 HTTP/SSE 回环；线上需显式开启及配置凭据 |

```sh
./scripts/check-consumer.sh
go run ./cmd/soak
go run ./cmd/modelcheck
```

本地协议通过不代表任意线上模型兼容，资源样本也不构成无泄漏保证。测量结果和具体边界见各入口文档。

[参与贡献](CONTRIBUTING.md) · [安全反馈](SECURITY.md) · [质量与发布流程](docs/specs/community-ci-release.md)
