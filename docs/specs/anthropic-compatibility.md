# Anthropic Messages 兼容性

SuperAgent 使用 Anthropic Messages 作为 Claude Code 兼容网关的模型传输。当前可用范围是文本、客户端工具和本文列出的输入计量。HTTP 使用 `anthropic-version: 2023-06-01`，接受 API Key 或 Bearer。 [Messages API](https://platform.claude.com/docs/en/api/messages/create)

| 缺口 | 处理与原因 |
| --- | --- |
| 网关在正文前发送只有签名的 `thinking` | 两类思考块都能解析并限额。纯文本完成只交付正文。签名属于续轮数据，和可见文本分开。 [流式事件](https://platform.claude.com/docs/en/build-with-claude/streaming) |
| 工具起始块省略 `input`、发 `null` 或先发占位对象 | 出现 `input_json_delta` 时，每个 `partial_json` 必须是字符串，分片必须独立拼成完整对象。未发送任何增量的静态对象仍可使用。收到 `message_stop` 后才允许派发。 [工具参数流](https://platform.claude.com/docs/en/agents-and-tools/tool-use/fine-grained-tool-streaming) |
| 下一轮工具结果需要原思考块 | 按原顺序回传 `thinking`、`redacted_thinking`、非空文字和 `tool_use`。空文本占位没有正文，跳过它可避免回传缺少 `text` 的块。原请求摘要绑定端点、模型、Run 和前缀。 [签名与工具续轮](https://platform.claude.com/cookbook/extended-thinking-extended-thinking-with-tool-use) |
| 网关在签名轮复用已发送的工具 ID | 发出 `ModelCompleted` 前用实际发送的历史 ID 校验整批。恢复时先核对已派发工具的原回执，再用原适配器离线校验尚待派发的签名批次。冲突批次新增执行次数为零。支持签名恢复的自定义 Mesh 可实现 `ContinuationValidator`。 |
| 断流或接管可能丢失续轮材料 | 活跃检查点和原工具回执各自保留必需数据。恢复沿原 `RunID` 读取，终态落盘前从检查点消息和结果清除思考块。同一工具轮暂缓重新压缩前缀，原前缀装不下时按预算停止。 |
| 正常停止、拒答、上下文耗尽和过载混在一起 | `stop_sequence` 正常收尾。`refusal`、`model_context_window_exceeded`、`pause_turn` 保留各自的停止原因。HTTP 402/413/429/529 与可识别的 SSE 错误按同一语义报告。Run 预算控制请求，适配器不做隐式重试。 [停止原因](https://platform.claude.com/docs/en/build-with-claude/handling-stop-reasons) · [HTTP 与 SSE 错误](https://platform.claude.com/docs/en/api/errors) |
| 本地 token 估算难以跟随供应商 | 模型输入配置可选 `UseProviderCount`。计数沿用实际发送的模型、系统提示、消息和工具。保留宿主计量接口，避免给未声明计数能力的网关额外发送请求。 [官方计数端点](https://platform.claude.com/docs/en/api/messages/count_tokens) |

`-discard-thinking` 用于经验证允许省略思考块的网关。官方服务端工具、媒体内容、特定 beta 扩展和 Claude Code 的订阅授权分别有自己的契约，尚未纳入当前本地客户端工具链。

## 验收

- `internal/anthropic` 验证纯签名流、块预算、异序或截断、前缀变更、停止原因和计数请求。
- `tests/sdk` 用可接受 `{}` 的工具验证空、缺失或 `null` 的参数增量均不会触发调用。
- `cmd/superagent` 验证两轮签名各执行一次，覆盖回执落盘后重启、派发前重启和检查点里的重复 ID。终态检查点和会话 JSONL 清除续轮数据。
- 当前 CC Switch 的 `claude-sonnet-5` 以原生模式完成中文对话和本地搜索。实测首轮有仅签名的 `thinking`，`tool_use` 省略 `input` 后分片发送参数，次轮接受原签名和配对结果并输出正文。
