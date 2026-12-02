# 十分钟 Go SDK 上手

准备 Go 1.27（仓库固定 1.27.4）和 Darwin/macOS 或 Linux。在仓库根目录运行以下命令。模型完全在本地生成固定事件；首次构建可能需要下载 Go 依赖，运行时无需 API Key、供应商网络或个人配置。

```sh
export SUPERAGENT_ANTHROPIC_LIVE=0 SUPERAGENT_ANTHROPIC_EVAL=0
go run ./examples/streaming
go run ./examples/tools
go run ./examples/recovery
```

三个命令都会核对结果，行为不符时以非零状态退出。工具和恢复的临时目录在父进程正常退出时清理，包括示例中被杀掉的子进程所留状态。

## 1. 流式对话

[完整源码](../../examples/streaming/main.go) 通过公开的 `NewMesh`、`NewClient` 装配模型，再调用 `Start → Observe → Wait`。

```text
delta: "Hello"
delta: ", "
delta: "SuperAgent!"
Wait: Succeeded answer="Hello, SuperAgent!" deltas=3
```

`Observe` 的增量用于展示，`Wait` 的完整结果用于确认答复和提交历史。关闭观察流只停止观察；停止 Run 要调用 `Cancel`。观察有缓冲上限，慢消费者断流后仍应读取 `Wait`。

## 2. 授权与预算

[完整源码](../../examples/tools/main.go) 在临时目录创建 `docs/health.txt`，只授权 `developer` 用内置搜索读取 `docs` 前缀。调用者由宿主认证并经 `ResolveCaller` 解析；示例的上下文身份仅用于模拟这个边界。

```text
guest: access denied; model_calls=0 tool_calls=0
developer: Succeeded answer="status=ready" tool_calls=1 scanned_bytes=13
budget: BudgetExceeded stop=tool_request_limit dispatched=1 requested=2
```

```mermaid
flowchart LR
    caller[宿主确认调用者] --> grant[AllowedTools 授权]
    grant --> select[StartRequest 选择工具和环境]
    select --> check[逐次检查路径和预算]
    check --> read[只读搜索临时文件]
    read --> result[回执进入模型上下文]
```

`Tools` 选择本次可用工具，`AllowedTools` 决定宿主允许什么。模型无权扩大权限。示例设定最多 2 次模型请求、1 次工具请求、1024 扫描字节、8 KiB 输出及 30 秒运行时长；请求预算受宿主 `BudgetCaps` 限制。最后一轮故意请求两次工具，第二次在派发前停止。

## 3. 真正跨进程恢复

[完整源码](../../examples/recovery/main.go) 自动启动和等待独立 OS 子进程退出，再启动恢复进程。每个分支都打印不同 PID、相同原 RunID，以及 `model_calls=0`。

```mermaid
flowchart TB
    terminal[进程 A：Wait 得到终态，尚未提交会话] --> exit[进程 A 退出]
    exit --> save[进程 B：InspectPending = save]
    save --> commit[CommitPendingResult → ReadTurn = Succeeded]
    inflight[进程 C：模型请求已经在途] --> kill[父进程杀掉 C，等待锁释放]
    kill --> inspect[进程 D：InspectPending = continue]
    inspect --> recover[Recover 原 RunID → Failed]
    recover --> stop[model_step_interrupted，未重发模型]
```

正常分支展示的是**可信终态读取并提交**：`Session.Start` 自动启用持久检查点；原进程在 `Wait` 后退出，恢复进程用 `CommitPendingResult` 保存原结果，`ReadTurn` 确认答复和版本 1。

模型在途分支的 `continue` 只表示发现了可对账的原检查点。`Recover` 检查到未完成的模型请求后，以 `Failed / model_step_interrupted` 收尾；它不代表一定能继续生成答复。恢复进程的模型绑定会记录任何意外派发，命令断言调用次数为零。

| 重启时证据 | 当前行为 |
| --- | --- |
| 保留期内的完整终态 / 已封存会话结果 | 保存原结果，已提交的历史可用 `ReadTurn` 读取 |
| 可继续的安全检查点 | 使用原 RunID、消息、剩余预算与截止时间继续；本例的正常分支演示上面的终态路径 |
| 模型请求在途，完整回复未落盘 | 明确失败；不自动重发供应商请求 |
| 工具调用在途 | 查询原调用的持久回执；效果仍无法确定时返回不明结局，不盲目重做 |
| 检查点缺失、绑定变化、结果过期或证据不可信 | 返回错误或不明状态，由宿主处理；不能自动变成一次新 `Start` |

宿主要保留同一私有状态目录、调用者、运行器和组件绑定版本。本例的 `BindingVersion` 固定为 `offline-recovery-v1`，结果保留一分钟。实际替换组件语义时应更新版本；恢复不能重置原 Run 的预算或截止时间。

## 接入自己的程序

从[流式示例](../../examples/streaming/main.go)开始，将[示例装配与模型流](../../examples/internal/demo/demo.go)换成宿主实现。模型实现 `ModelProvider.Generate`，流实现 `Recv` / `Close`，用 `ModelCompleted` 交付完整有效回复。真实供应商可通过[模型工厂](model-factory.md)绑定。

会话用 `OpenSession` 管理本地历史，或用 `OpenSessionWithStore` 注入 [session.Store](../../session/store.go)。开发期只维护当前存储格式，升级没有自动迁移承诺；三个示例不需要保留旧数据。

[安装与当前边界](../../README.md) · [SDK 生命周期](go-sdk.md) · [授权](run-authorization.md) · [预算](run-budget.md)
