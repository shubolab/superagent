# Run 生命周期观测

在宿主的 `RunnerConfig.RunHook` 中接收元数据。默认 `nil`，不开启观测。各条 `Observe` 订阅独立于此回调。

```mermaid
flowchart LR
    A[新 Run: fresh] --> B[activated]
    C[恢复未完成 Run: recovered] --> B
    B --> D[执行 / 恢复核对 / cleanup]
    D --> E[结果持久化或存储失败]
    E --> F[finished]
    G[读取保留终态: retained-terminal] --> H[retained]
```

| 来源 | 通知 | 耗时含义 |
| --- | --- | --- |
| `fresh` | `activated` → `finished` | 本次本地运行，包括 cleanup |
| `recovered` | `activated` → `finished` | 本次恢复接管，不含之前运行与停机时间 |
| `retained-terminal` | `retained` | 零；只是读取已有结果 |

`activated` 表示运行器开始负责该 Run，不代表调用模型。恢复可能直接确认中断并结束。重复 `Start`/`Recover` 命中内存中的同一 Run 时不会重复通知；其他运行器首次读取保留终态时会通知 `retained`。

```go
cfg.RunHook = func(m contract.RunMetadata) {
    // 用 Runner + Subject + RunID 关联宿主 trace。
    // 在 finished 上记录本地耗时、Outcome、Stop、Failure、Cleanup、Usage。
}
cfg.RunHookBuffer = 64 // 零也使用 64；负数无效。
```

离线 slog 示例：`go run ./examples/observability`。它仅使用标准库，按字段记录身份、模型引用、阶段、时间、结果、停止码、cleanup、用量及丢弃数。

- 消息、工具参数、凭据、错误原文和请求 context 不进入通知。身份与模型引用由宿主定义，也应避免携带秘密。
- `finished` 在结果发布（含 cleanup）或存储失败边界产生。存储失败时 `Failure` 有值、`Outcome`/`Stop` 留空；`Wait` 仍返回原存储错误。失败可能早于 cleanup；此时 `Cleanup` 仅描述当时本地状态，空值不确认清理已完成，也不证明结果已持久化。
- 回调异步执行，在运行器锁之外；同一运行器串行，不同运行器可并发。可重入 `Wait`/`Cancel`；`Wait` 不等待通知完成。panic 被隔离，不改变 Run 结果。
- 宿主回调须及时返回、不得调用 `runtime.Goexit`。每个运行器最多一个派发协程，队列空时退出；阻塞不会拖住业务，但会拖住该运行器的后续通知。
- 队列满时丢弃新通知，下一次实际派发的 `Dropped` 报告丢弃数。开始或结束通知都可能丢失；进程退出也不保证送达。hooks 适合遥测，不作为计费账本或业务提交凭证。宿主 exporter 同样应有界。

`Usage` 是独立副本，仅包含已提交的模型用量；取消或失败时可能不完整。`Elapsed` 在业务终点取值，不包含排队与回调耗时。宿主应按来源区分执行指标与保留结果读取，避免重复计数。
