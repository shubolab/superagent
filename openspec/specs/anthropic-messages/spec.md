# anthropic-messages Specification

## Purpose

定义 Anthropic Messages 请求、流式完成标记和工具回传到 SDK 模型契约的映射。

## Requirements

### Requirement: 规范请求与工具回传

适配器 MUST 将模型绑定、指令、历史、工具声明及配对结果编码为 Anthropic Messages 请求，通过供应商客户端持有的凭据发起单次请求。

#### Scenario: 两轮读取
- **WHEN** 第一轮提出本地搜索，第二轮使用规范回执请求模型
- **THEN** 第二次 HTTP 请求带同一工具声明、配对的 tool_use 和 tool_result，返回最终文本及用量

#### Scenario: 结构化网关错误
- **WHEN** HTTP 或 SSE 报告鉴权、计费、模型不存在、请求过大、限流或过载
- **THEN** Wait 提供对应停止原因。适配器发送一次请求，错误只暴露归一化状态

### Requirement: 流式完成和资源上限

适配器 MUST 将文本增量与完整 ModelCompleted 分开。解析时限制帧、累计规范输出及工具参数，并随请求取消关闭响应。

#### Scenario: 工具参数被拆分
- **WHEN** SSE 工具起始块的 `input` 是对象、`null` 或省略，随后分片交付工具 JSON 和完整结束信号
- **THEN** 结束信号前工具零派发。最终参数为 JSON 对象时才派发一次，缺少完整对象时以协议错误收尾

#### Scenario: 异常增量与静态参数对象
- **WHEN** 起始块的 `input` 是对象，但收到缺少 `partial_json` 或值为 `null` 的增量，或者增量最后未拼成对象
- **THEN** 以协议错误结束，工具零派发。起始对象仅用于完全没有参数增量的块

#### Scenario: 中断或超限
- **WHEN** SSE 提前 EOF、参数无效、达到 max_tokens 或超过 SDK 字节限额
- **THEN** 没有完整回复和工具执行，Run 得到相应的截断、协议或预算终态

#### Scenario: 有效完成与不同终止原因
- **WHEN** 完整 SSE 以 `stop_sequence`、`refusal`、`model_context_window_exceeded` 或 `pause_turn` 结束
- **THEN** `stop_sequence` 无工具时正常完成。后面三种分别报告拒答、上下文耗尽、服务端工具暂停。未确认预览不进入历史，工具派发次数为零

### Requirement: 原样续接签名工具轮

Anthropic 适配器 MUST 接受有界 `thinking`、`signature_delta` 与 `redacted_thinking`。默认保留同一 Run 中需要回传的思考块和块顺序，按原请求前缀绑定。续轮材料随活跃检查点保存并计入字节上限，终态不暴露到预览、结果和会话历史。兼容网关可显式配置丢弃模式。

#### Scenario: 原工具已执行，重启后继续签名续轮
- **WHEN** 有签名和加密思考块的工具回复完整结束，原工具回执落盘后进程退出
- **THEN** 新进程使用原回执和原顺序续轮，原工具仅执行一次。续轮回传原签名和原工具 ID，终态检查点和会话历史不含思考块
- **AND** 前缀、模型、端点或 Run 身份改变时，停止在本地，续轮请求数为零

#### Scenario: 签名续轮遇到空文本或重复工具 ID
- **WHEN** 签名工具轮包含空文本占位，或一个工具 ID 与网关已收到的历史 ID 重复
- **THEN** 空文本占位不进入下轮请求，其余块保持原顺序。重复 ID 在完整事件发出前停止，冲突批次零派发
- **AND** 恢复已保存的待执行批次时先核对已有回执。验证尚待执行的签名批次时模型请求为零，冲突批次没有新增工具执行

### Requirement: 显式使用供应商输入计数

配置 `UseProviderCount` 的模型 MUST 对发送用的同一份输入调用 `/v1/messages/count_tokens`。计数请求沿用鉴权和端点前缀，去除生成专用的 `stream` 和 `max_tokens`，计量摘要绑定原生成请求。计数缺失或无效时返回计量不可用。

#### Scenario: 核对同一份结构化输入
- **WHEN** 提供方支持官方计数端点，SDK 计量带系统提示和工具定义的输入
- **THEN** 两个请求的模型、提示、工具和消息相同，窗口检查使用 `input_tokens`，生成校验使用原生成请求摘要
