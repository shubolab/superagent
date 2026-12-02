# 安全反馈与信任边界

优先通过 [GitHub 私密漏洞报告入口](https://github.com/shubolab/superagent/security/advisories/new) 反馈安全问题。若入口不可用，请开一个仅请求私密联系渠道的 Issue，再通过确认的私密渠道提供细节。

报告包含受影响提交、复现步骤、影响范围和可用修复建议。请移除凭据、私人对话和工作区内容。

## 当前边界

```mermaid
flowchart LR
    host[受信宿主与已登记组件] --> policy[主体、工具与预算授权]
    policy --> tools[按次授权的工具调用]
    tools --> env[受控工作区访问]
```

- 进程内宿主和已登记的 Go 组件属于受信代码。路径权限和预算约束不能隔离恶意进程内代码；需要隔离的工具应使用能兑现隔离要求的执行环境。
- 模型输出与工具参数不构成授权。主体、工具、工作区和额度由宿主策略决定。
- mTLS 验证远程工具连接身份；远程工具提供方仍负责业务授权和实际执行边界。
- 会话、检查点和产物可能包含输入与工具结果。部署方应保护状态目录和备份，并按业务要求处理保留数据。

当前维护对象是 `main` 的开发格式。详细契约见 [运行授权](../specs/run-authorization.md)、[执行环境](../specs/execution-environment.md) 和 [远程工具传输](../specs/mesh-transport.md)。
