# SuperAgent

SuperAgent 是可嵌入 Go 程序的 Agent 执行底座，附带独立 TUI。SDK 和 TUI 共用进程内运行器，支持流式回复、授权工具调用、预算控制和本地进程重启恢复。

项目开发中，公开 API 和存储格式尚未稳定。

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
| Go SDK | `Start`、`Observe`、`Wait`、`Cancel`；多轮模型/工具循环；宿主可替换模型、工具、环境和会话存储 |
| 工具与预算 | 按调用者、工具和工作区前缀授权；限制请求次数、输入/输出字节、扫描字节和运行时长；内置只读单文件搜索 |
| 会话与调度 | 本地历史、按 Run 提交；同一会话一个待提交 Run，独立会话可并发；TUI 支持 1 或 2 个运行名额 |
| 本地恢复 | 原 RunID、检查点、可信终态和工具回执；受原截止时间、绑定和结果保留期约束。模型在途不能安全重发时明确失败，工具效果不明时保留不明结局 |
| 适配器与传输 | Anthropic Messages / 兼容网关；mTLS 远程工具。本地运行器、文件环境和持久化目前面向 Darwin/Linux |

沙箱、远程运行器与通用远程执行环境尚无内置实现。本地状态采用当前开发期格式（会话历史为 `.session.jsonl`，另有索引、检查点及回执），不承诺旧格式兼容或自动迁移。升级前保留需要的状态，并核对格式；示例状态可以直接重建。

## 使用真实模型的 TUI

配置 `ANTHROPIC_API_KEY` 或 `ANTHROPIC_AUTH_TOKEN` 后运行：

```sh
go run ./cmd/superagent -model <模型ID>
# 或安装当前检出的源码到 GOBIN（默认 GOPATH/bin）
go install ./cmd/superagent
```

真实模型需要网络和供应商凭据。兼容网关可设 `ANTHROPIC_BASE_URL`。`Ctrl+N` 新建对话，`Ctrl+S` 打开历史，`-parallel 2` 允许两条会话同时运行；文件搜索需显式传 `-workspace <目录>`。详见 [TUI](docs/humanized/tui.md)。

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
