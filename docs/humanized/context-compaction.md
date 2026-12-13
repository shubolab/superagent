# 上下文什么时候压缩

会话先按历史窗口选择完整轮次。运行中可压缩发给模型的上下文，终端仍能浏览原始历史。
编程模式默认启用压缩。[用户配置](tui.md#上下文窗口)中的 `context_tokens` 设置窗口，启动参数 `-context-tokens` 可临时覆盖，传 0 可关闭。

```mermaid
---
config:
  flowchart:
    nodeSpacing: 28
    rankSpacing: 26
---
flowchart TB
    count["模型派发前 · 计量完整输入<br/>从窗口预留输出和余量"]
    count -->|低于门槛且未超限| send["按预算发送"]
    count -->|到达门槛或超限| keep["保留全部用户消息原文<br/>以及固定约束和近期轮次"]
    keep --> shrink["先用证据引用缩减旧正文<br/>空间仍不足时摘要旧轮次"]
    shrink --> check["校验来源、配对和剩余额度"]
    check -->|通过| send
    check -->|候选失败| fallback["依次检查缩减视图、<br/>补齐后的上版和完整原文"]

    classDef bound fill:#166071,color:#fff,stroke:#166071;
    class count,keep bound;
```

终端按每字节 1 token 保守估算，默认在可用输入窗口的 **80%** 触发，目标压到 **60%**，每轮运行最多尝试生成 3 次摘要。
修改 [配置文件](configuration.md) 的 `compact_percent` 可调整触发点，目标随之设为触发点的四分之三。
窗口先扣掉输出预留和计量余量，还要满足 Run 的输入字节预算。SDK 宿主可以按模型调整这些参数。

例如，一个工具轮次里写了两份文件，工具声明和两个结果一起保留或一起归入摘要。可找回的产物用引用保留证据，未知的工具结果仍由 Run 的原规则收尾。宿主从 `Wait` 取得的仍是原始已提交消息。

适配器发送前核对计量指纹。源引用经授权可按页回查；连续压缩时，用户消息的原文和顺序都保留。回退到上版视图时，运行器先补齐新提交的消息，再复核来源和剩余额度。

恢复同一 Run 时，运行器沿用已确认的摘要和剩余预算，从原始消息重建回查内容。
若中断时摘要请求已经派发、结果尚未确认，运行器会报告中断并停止。

[接口与验收用例](../specs/context-compaction-contract.md) · [触发参数、算法和调研依据](../specs/context-compaction.md) · [消息组装图解](message-assembly.md)
