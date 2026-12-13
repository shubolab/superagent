# Go SDK 宿主装配

## 从登记到运行

```mermaid
flowchart TB
    register["宿主登记进程内组件"] --> mesh["NewMesh<br/>验证并固定绑定"]
    mesh --> client["NewClient<br/>绑定一个运行器"]
    client --> start["Start<br/>运行器按引用校验授权"]
    start --> run["Run 使用首次受理的绑定"]

    classDef bound fill:#166071,color:#fff,stroke:#166071;
    class mesh,client bound;
```

| 登记项 | 对应内容 |
| --- | --- |
| 模型 | `ModelRef` 和装配好的模型适配器，供应商客户端可复用。 [模型工厂图解](model-factory.md) |
| 工具 | `ToolRef`、工具声明和实现 |
| 执行环境 | `EnvironmentRef` 和可兑现的执行能力 |

运行器只接入本次 Run 获准使用的工具。使用工作区的工具在派发前再取得按次环境授权。

## 接入编程工具

`NewCodingWorkspace(CodingConfig{...})` 返回一个执行环境和配套工具。
提供绝对路径、工作区别名、并发数、命令超时以及逐次审批回调。
不提供回调时拒绝写入和进程启动。命令以宿主账户执行，只在可信项目使用。

可选的 `ApproveCommands` 接收同一次回复中连续提出的多条命令。按原顺序返回等长的布尔切片，长度不符会拒绝整组。
单条命令和写入仍用 `Approve`。不设置批量回调时，每条命令各调用一次 `Approve`。
`Preview` 默认关闭。开启后 `Observe` 中会出现命令参数、文件路径和简短输出，只供可信观察者使用。

1. 在 `LocalEnvironments` 登记环境。按需选择工具，使用 `NewLocalReceiptTool` 包装各自的 `Tool`，保留参数校验函数。
2. 在 `AllowedTools` 为同一调用方配置工作区和前缀 `.`，根据工具声明显式授予写入和产物权限。
3. 写入和命令需要 `Recovery.Takeover` 与 `StartRequest.Takeover`。命令还需要 `NewLocalRetainedArtifactStore` 和原始输出预算。
4. 用 `Session.Start` 发起可恢复运行。若直接使用 `Client.Start`，应显式设置 `Recoverable`。会话、回执、检查点和产物放在工作区外部。

参见[终端装配](../../cmd/superagent/coding.go)和[可执行的 SDK 命令用例](../../tests/sdk/coding_command_test.go)。

## 后续混合部署示例

```mermaid
flowchart TB
    host["Go 宿主 / TUI"] --> client["Client 经 Mesh 调用"]
    client --> runner["远程运行器"]
    runner --> mesh["运行器自己的 Mesh 绑定"]
    mesh --> model["同进程 · 模型"]
    mesh --> tool["远程 · 工具"]
    mesh --> env["远程 · 执行环境"]

    classDef bound fill:#166071,color:#fff,stroke:#166071;
    class runner,mesh bound;
```

远程运行器用它所在进程的 Mesh 找组件。将工具移到独立进程时，保留相同 `ToolRef`，更新 Mesh 绑定。

[装配详细契约](../specs/go-sdk-assembly.md) · [Mesh 传输图解](mesh-transport.md) · [Go SDK 图解](go-sdk.md)
