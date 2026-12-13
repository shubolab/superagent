# 有限模型重试

默认只发送一次。终端通过[用户配置](configuration.md)的 `model_retries` 设置额外重试次数，或用 `-model-retries` 临时覆盖。
SDK 宿主可为一个 Runner 显式启用重试。

```go
runnerConfig.ModelRetry = &superagent.ModelRetryPolicy{
    MaxAttempts:    3, // 包括首次请求
    InitialBackoff: 200 * time.Millisecond,
    MaxBackoff:     time.Second,
}
```

最多 10 次尝试；退避从 `InitialBackoff` 开始倍增，封顶于 `MaxBackoff`，两者须为正且不超过一分钟。`nil` 或零值沿用单次行为。禁用重试时两个退避值须为零。装配时校验并复制配置。

```mermaid
flowchart TD
    A[检查原 Run 的期限、取消和余额] --> B[每次扣一次请求与本次输入字节]
    B --> C[持久化在途意图]
    C --> D[调用 Generate / Open 一次]
    D --> E{返回了流？}
    E -->|是| F[关闭错误流或读取；不重发]
    E -->|否| G{明确限流或过载？}
    G -->|否| H[失败]
    G -->|是| I{仍有尝试与预算？}
    I -->|是| J[可取消退避]
    J --> A
    I -->|否| K[按最后错误或预算收尾]
```

仅接受 `ErrModelRateLimited`、`ErrModelOverloaded` 或其单链包装。Anthropic 的 HTTP 429、529 分别对应这两类。认证、协议、截断、普通网络故障、结果不明和 `errors.Join` 都不触发重试。返回非空流时，即使同时返回错误，也会关闭流且不重发。

主请求与压缩摘要使用同一策略和同一份预算。摘要失败后仍按原规则回退视图；摘要尝试已花费的次数、输入和时间不会退还，可能使后续主请求没有足够预算。摘要诊断的输入字节是全部尝试之和。

| 停止原因 | 主请求结果 |
| --- | --- |
| 下一次准入缺次数或输入字节 | `BudgetExceeded` / `model_request_limit` 或 `model_input_limit` |
| 已达 `MaxAttempts` | `Failed`，保留最后一次模型错误，例如 `model_overloaded` |
| 取消或原 Run 到期 | `Cancelled` / `run_cancelled` 或 `TimedOut` / `run_deadline` |
| 在途请求或退避期间重启 | `Failed` / `model_step_interrupted`，不恢复重发 |

供应商适配器和自定义 wrapper 每次调用只能发送一个外部生成请求，须关闭其内部重试。工具调用与副作用恢复规则沿用原有边界。
[可恢复的上下文压缩](../specs/context-compaction-contract.md#可恢复-run)会保留已选摘要和原文引用。摘要在途或退避时重启，同样停止且不重发。
