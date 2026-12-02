# 模型协议探测

`modelcheck` 通过公开 SDK 和内置 Anthropic Messages 适配器验证协议路径。默认使用本机 HTTP/SSE fixture，无需 API Key，不读取线上凭据。

```sh
go run ./cmd/modelcheck
go run ./cmd/modelcheck -help
```

```mermaid
flowchart LR
    A[文本流请求] --> B[检查 delta 与终态用量]
    B --> C[请求纯本地 probe 工具]
    C --> D[核对工具回执与模型续轮]
    D --> E[JSON 能力报告]
```

| 报告状态 | 含义 |
| --- | --- |
| `pass` | 本次观察到该能力；不代表所有模型或网关均支持 |
| `inconclusive` | 证据不足，例如模型未调用工具、拒绝提示或预算不足 |
| `fail` | 本次探测失败；分类区分认证、限流、过载、超时、截断和协议错误 |
| `not_tested` | 未测试；目前包括 count_tokens 和签名思考 |

默认报告为文本流、usage、客户端工具三个 `pass`，生成请求数为 3，本地工具调用数为 1。工具只返回固定回执，不访问文件、网络或执行模型提供的代码。报告不包含端点、模型 ID、消息正文、工具参数、凭据和原始错误。

本轮兼容矩阵（2026-12-02；[原始 fixture 报告](../specs/model-conformance-fixture.json)）：

| 能力 | 本机 HTTP/SSE fixture | 真实线上供应商 |
| --- | --- | --- |
| 文本流 | `pass` | 未实测 |
| 终态 usage | `pass` | 未实测 |
| 客户端工具与续轮 | `pass` | 未实测 |
| count_tokens | `not_tested` | 未实测 |
| 签名思考 | `not_tested` | 未实测 |

重新运行默认命令即可复核 fixture 列；它验证适配器协议路径，不证明某个线上模型的行为。

线上入口需显式给出全部连接参数。凭据由宿主预先放入指定环境变量；以下仅展示命令形式，本轮没有运行线上探测：

```sh
modelcheck -live -endpoint https://api.anthropic.com -model MODEL_ID \
  -credential-env MODEL_CHECK_KEY -auth api-key
```

HTTPS 为线上连接方式；HTTP 仅接受 loopback IP，便于本地网关验收。URL 不接受 userinfo、query 或 fragment。`-auth bearer` 可用于已验证的兼容网关。省略 `-live` 时传入连接参数会直接拒绝，不会悄悄切换到线上。

最多 3 次生成请求、1 次工具调用，无重试；默认总期限 15 秒，每个请求向供应商授予最多 128 个输出 token，每个 Run 输入 16 KiB、输出 4 KiB。可调整值及上限见 `-help`。token 上限是请求参数，仍依赖供应商执行；字节预算及取消由 SDK 执行。报告只记录已提交的观测用量，不据此估算费用，也不承诺货币费用上限。

二进制退出码：0 为通过或帮助，1 为探测失败，2 为配置/凭据前置拒绝，3 为不确定。宿主可用自己维护的不含秘密的文件名关联网关和模型，保存 JSON 作兼容矩阵；`live` 只表示使用了显式配置的端点，不证明其为真实线上服务。

[契约与本地验证](../specs/model-conformance.md) · [模型兼容范围](model-compatibility.md)
