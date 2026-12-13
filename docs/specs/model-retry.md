# 模型重试契约

`RunnerConfig.ModelRetry *ModelRetryPolicy` 是 Runner 级配置，装配时复制。根包和 `contract` 导出同一类型；不改变 Start 请求或存储格式。

| 字段 | 约束 |
| --- | --- |
| `MaxAttempts` | 0..10，包含首次请求；0、1 禁用重试 |
| `InitialBackoff` | 启用时 > 0；禁用时 = 0 |
| `MaxBackoff` | 启用时 `InitialBackoff <= MaxBackoff <= time.Minute`；禁用时 = 0 |

无效配置以 `ErrInvalidConfiguration` 拒绝装配。无随机抖动和供应商等待提示；第 n 次重试等待 `min(InitialBackoff * 2^(n-1), MaxBackoff)`，最多 9 次等待，每次受原 Run 上下文取消。不会创建新的执行期限。

## 请求边界

- 仅在 `Generate` / `Open` 返回 **nil 流** 且错误为 `ErrModelRateLimited`、`ErrModelOverloaded` 或通过 `Unwrap() error` 单链包装到这两个 sentinel 时重试。`Unwrap() []error` / `errors.Join`、任意网络错误和其他错误不重试。自定义 `Is` 匹配本身不授予重试资格。
- 一旦获得流，即使尚未接收首个事件，也不再重试。`Recv` 报限流、过载、认证、协议、截断或 EOF 均沿原终态处理。非空流与错误同时返回时，关闭流并停止；Mesh 保留这两项信息直到运行器裁决。
- provider、adapter client、opener 和 wrapper 每次调用最多发送一个外部生成请求。不得在内部重发，再向 Runner 报告为一次尝试。内置 Anthropic 适配器每次调用只发一次；HTTP 429 / 529 为明确拒绝，HTTP 5xx 普通故障不授予重试资格。
- 重试对主请求和压缩摘要一致。每次使用同一个逻辑 `RunID` / `Step` 和冻结输入的新副本，不重新压缩、不重新执行工具；输入指纹和输出授予保持一致。`MaxCompactionsPerRun` 仍计逻辑摘要任务，`MaxAttempts` 限制其中的外部生成尝试。

## 预算与持久化顺序

每次尝试：检查 Run 状态 → 检查次数及输入余额 → 扣一次 `ModelRequests` 和本次规范输入字节 → `recordModelIntent` → 调用外部模型。保存失败或取消后不再派发。失败尝试的额度不退还；已返回的输出仍按原流规则结算。

同一 Step 内，严格递减的 `Balance.ModelRequests` 区分尝试，无需新增持久化字段。每次写入意图复位 `ModelAdmitted`；lease 仅为余额相同的同一次尝试保留并发准入标记，新尝试必须重新准入。重复准入、过期 owner 和旧 revision 继续由原租约边界拒绝。

`ModelInFlight` 在拒绝后及整个退避期间保持 true。主请求在完整结果落盘时清除标记。
[可恢复的压缩摘要](context-compaction-contract.md#可恢复-run)在选定摘要或回退视图与预算一同落盘时清除标记。
在途标记尚未清除时崩溃，恢复以 `model_step_interrupted` 停止，不重发原请求或启动下一次重试。工具意图、回执、效果未知和副作用边界不变。

## 停止裁决

| 边界 | 主请求终态 |
| --- | --- |
| 准入次数为零 | `BudgetExceeded` / `StopModelRequestLimit` |
| 输入不足 | `BudgetExceeded` / `StopModelInputLimit` |
| 可重试错误且仍有尝试，但预算不够 | 立即以上述预算码停止，不等待或发送 |
| 最后一次允许的尝试失败 | 原错误映射，例如 `StopModelRateLimited`、`StopModelOverloaded`；即便这次也恰好用完预算，仍保留最后错误 |
| 非重试错误 | 原错误映射 |
| 取消 / 原截止时间 | 原停止裁决优先 |

预算检查中次数优先于输入。预算停止详情携带原配置上限和同一 Step。

摘要是可选工作：尝试耗尽、错误或摘要重试预算不足时，沿原压缩候选回退，不单独把摘要错误作为 Run 终态。回退重新核对剩余预算，后续主请求不足时以相应预算码停止；可发时正常继续。没有额外保留的主请求额度。`ContextCompactionDiagnostic.SummaryInputBytes` 累计摘要所有已准入尝试，输出和 Usage 继续按实际收到的流结算。

## 验证

定向测试覆盖默认单次、配置校验和复制、请求与输入逐次扣减、同一输入快照、有限退避及原期限、取消、最后错误、流前后错误、混合错误、摘要回退及预算、每次请求前持久化、退避和在途恢复、lease 每次重新准入及同次拒绝重复准入。时间测试使用 `testing/synctest`；持久化成功路径用纳秒退避和受控快照。
