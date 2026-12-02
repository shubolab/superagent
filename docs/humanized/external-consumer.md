# 独立模块接入验收

`tests/consumer` 使用独立 module path `example.com/superagent-consumer`，通过本地 `replace` 消费当前检出。它只直接导入公开 SDK，不借用仓库的内部测试或示例夹具。

```mermaid
flowchart LR
    A[独立 Go module] --> B[公开 SDK + 自定义模型工厂]
    B --> C[限流重试 → 只读工具 → 可信终态]
    C --> D[新建宿主装配 → 恢复原终态]
    D --> E[提交会话 → 重开读取]
```

从仓库根目录执行；也可从其他目录使用脚本绝对路径：

```sh
./scripts/check-consumer.sh       # vet、普通、race
./scripts/check-consumer.sh test  # 或 vet / race
```

脚本使用仓库固定的 Go 版本，关闭 Go workspace，并以只读模块模式运行。首次使用可能下载 `go.mod` 中的依赖；依赖缓存已准备好时，可运行：

```sh
GOPROXY=off GOSUMDB=off ./scripts/check-consumer.sh
```

模型、认证来源和文件夹具均由测试自建，不读取 API Key，不调用线上模型；状态写入测试临时目录。持久会话中的工具需提供回执，示例将 `NewLocalReceiptTool` 放在计数装饰器外层，保留注册工具的回执能力。

此验收证明当前源码可以被独立模块装配。它在同一测试进程中新建宿主并重开本地状态，不代表真实跨进程崩溃验证、已发布版本下载或第三方生产采用。支持范围与本地持久化相同：Darwin/Linux。

[验收记录](../specs/external-consumer-acceptance.md) · [SDK 装配](go-sdk-assembly.md)
