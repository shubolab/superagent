# 模型与网关兼容范围

内置适配器实现 Anthropic Messages。模型名由宿主配置，模型名相同不代表网关实现了相同能力。其他协议可通过 `ModelProvider` 或模型工厂的自定义 `ModelAdapter` 接入。

| 接入方式 | 当前实现 | 验证依据 |
| --- | --- | --- |
| Anthropic Messages | 文本流、客户端工具、签名思考续轮 | 本地 HTTP/SSE 回环验收；不代表每个线上模型都已实测 |
| Anthropic 兼容网关 | 同一协议；可选 API Key 或 Bearer | 已有单个网关的对话和搜索实测记录；新网关需逐项验收 |
| OpenAI Responses / Chat Completions、Gemini 等协议 | 无内置适配器 | 由宿主登记实现，不能只替换 endpoint |

## 新网关接入核对

| 能力 | 网关需要满足 | SuperAgent 的边界 |
| --- | --- | --- |
| HTTP 与认证 | `POST <endpoint>/v1/messages`，接受对应认证方式及 `anthropic-version: 2023-06-01` | 默认 `x-api-key`，显式选择 Bearer；不跟随重定向 |
| 流式回复 | `text/event-stream`，完整块边界与 `message_stop` | 截断或非法流以明确失败结束，不派发未完成批次 |
| 客户端工具 | 工具参数为完整 JSON 对象，结果按调用 ID 配对 | 工具仍受宿主授权和 Run 预算约束 |
| 签名思考续轮 | 接受原序思考块、文字与工具批次 | 默认保留签名；只在已验证可省略的网关启用 `DiscardThinking` / `-discard-thinking` |
| 输入 token 计量 | 宿主计量器，或显式声明支持 `count_tokens` | 未声明供应商计数能力时不探测计数端点；字节预算与 token 窗口分别校验 |
| 故障与恢复 | 明确区分限流、过载、拒绝与协议失败 | 已建立的流不自动重发；恢复保留原绑定和 RunID，模型在途无法确认时明确失败 |

媒体、官方服务端工具、特定 beta 扩展与订阅授权尚未包含在内置客户端工具链中。

接入前先跑离线协议验收；真实模型验收需要另行配置凭据和费用预算：

```sh
SUPERAGENT_ANTHROPIC_LIVE=0 SUPERAGENT_ANTHROPIC_EVAL=0 go test -count=1 ./tests/sdk -run '^TestAnthropic'
```

[模型工厂](model-factory.md) · [协议细节与实测记录](../specs/anthropic-compatibility.md) · [SDK 上手](quickstart.md)
