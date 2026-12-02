# Modelcheck probe contract

基线 `a36277e`；新增 `cmd/modelcheck`，仅使用公开根包 API，不修改适配器、Runner 或存储格式。本轮没有调用线上模型。

## Probe boundary

| 阶段 | 生成请求上限 | 通过依据 |
| --- | ---: | --- |
| 文本 | 1 | Observe 收到至少一个非空 delta，Wait 返回成功；usage 单独确认是否存在 |
| 客户端工具 | 2 | SDK 实际派发一次无副作用工具，可信消息保留固定回执，模型续轮成功 |
| count_tokens / 签名思考 | 0 | `not_tested`；不隐式探测计数端点，不强迫模型产生思考 |

同一个模型绑定与长寿命 HTTP 客户端服务两个独立 Run。文本预算为 1 次生成，工具预算为 2 次生成/1 次工具；额外公开 provider 包装器把整次探测封顶为 3 次 Generate。ModelRetry 保持 nil；认证、429、529、任意网络错误和流错误都不重发。内置适配器单次 Generate 只发送一次请求，且不跟随 HTTP 重定向。

工具没有环境或工作区授权，只返回 `probe-ok`。模型不调用工具时返回 `inconclusive/tool_roundtrip_not_observed`；重复工具请求最终受原工具/模型预算停止，不增加无限续轮。预算不足为 `inconclusive/budget_limit`，模型拒绝/暂停为 `inconclusive/model_declined`，均不等于永久协议不兼容。失败文本探测不继续派发工具探测。

## Bounds and data

- 默认命令只启动 loopback HTTP/SSE fixture，验证请求 route、模型、stream、max_tokens、工具名称及原始 tool_use_id 的回传；第三次请求确实包含适配器编码的 assistant 工具调用与 user 工具回执。
- 只有显式 `-live` + endpoint + model + credential-env 才解析凭据并使用指定端点。HTTP 只接受 loopback IP；HTTPS 接受显式配置的宿主。拒绝 URL 凭据、查询、片段、非法端口和控制字符；model 不接受空白/控制字符。凭据只从用户指定的环境变量读取，不能作为 CLI 参数。帮助不建绑定、不读取环境，也不发请求。
- 总期限 `100ms..1m`（默认 15s）；SDK 在退出路径 Cancel/Wait，收尾另有最多 1 秒上下文；模型绑定 Close 另有 1 秒上限。输入 `1..64 KiB`、输出 `256 B..16 KiB` 为每个 Run 的累计字节预算；工具回执也受输出预算约束。每次请求的 max_tokens 为 `16..1024`，默认 128，由供应商执行；最多三个请求不等于固定费用。
- JSON schema=1，包含 mode、status/code、generation_requests、local_tool_calls、limits、capabilities 与 observed_usage。用量是可信终态中已有的提交值，失败/取消时可能不完整；不累计未知在途用量、不推算货币费用。不回显模型/端点，也不序列化消息、参数、凭据、原始错误或供应商响应正文。配置解析错误同样只输出固定分类。
- Exit 0: 核心三项通过或帮助；1: 探测执行失败；2: 配置或凭据前置拒绝；3: 无失败但至少一项不确定。`not_tested` 不影响这三项的总状态。`fail` 描述当次执行，不宣称供应商永久不兼容。

## Verification

工具链 Go 1.27.4 / Darwin amd64，2026-12-02；live/eval 开关为 0。所有服务均为本机 `httptest`，无外部供应商请求。

```sh
go test ./cmd/modelcheck -count=1 -timeout=30s
go test -race ./cmd/modelcheck -count=1 -timeout=45s
go vet ./cmd/modelcheck
go run ./cmd/modelcheck
go run ./cmd/modelcheck -help
```

[model-conformance-fixture.json](model-conformance-fixture.json) 为上述默认命令的实际 JSON 输出；无时间戳和随机 ID，可重新运行并逐字段比较。人类可读矩阵见 [模型协议探测](../humanized/model-conformance.md)。fixture 的 token 用量来自固定协议帧，不是线上计费样本。

定向测试覆盖默认模式不读凭据、三次真实 HTTP/SSE 请求与工具回传、显式 live 的 loopback 装配及 Bearer 头、缺失/非法配置在请求前拒绝、帮助、脱敏、429/529/503、流中限流/截断/非法协议不重试、模型不调用工具、重复工具/输出预算、截止与重定向隔离。超时 fixture 使用显式 release 屏障收尾，不依赖服务端自动发现客户端断连。

本地 fixture 验收不能替代特定线上供应商/模型的实测。当前没有 count_tokens、强制签名思考、多媒体、服务端工具、效果打分或跨版本兼容证明；报告应与代码版本和宿主自行维护的模型映射一起保存。
