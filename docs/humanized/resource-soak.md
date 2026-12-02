# 离线资源压力与剖析

`cmd/soak` 用一个长寿命 Client 跑多个独立持久会话；只使用命令内的确定性模型与纯工具，不读取供应商凭据、不联网。

```mermaid
flowchart LR
    A[同一 Client / 多会话] --> B[并行一轮]
    B --> C[成功 / 已建流取消 / 预算耗尽]
    C --> D[核对请求与工具次数 / 提交终态]
    D --> E[轮间静止点 GC / 资源采样]
    E --> B
    E --> F[等待保留期 / Start 触发过期清理]
    F --> G[最终采样 / 删除临时状态]
```

默认 3 个会话、每会话 4 轮，轮间暂停 250ms：

```sh
go run ./cmd/soak

# output 必须是尚不存在的目录；只保留报告和 profiles。
go run ./cmd/soak -duration 90s -sessions 4 -interval 100ms -sample 10s \
  -output /tmp/superagent-soak-result -profile
go tool pprof -top -sample_index=inuse_space /tmp/superagent-soak-result/heap-after.pprof
go tool pprof -top -sample_index=alloc_space /tmp/superagent-soak-result/allocs.pprof
```

| 参数 / 输出 | 含义 |
| --- | --- |
| `-rounds` / `-duration` | 二选一。轮数 1..1000；时长 10ms..10m，表示停止开始新轮，当前轮及收尾仍会完成；时长模式也最多 1000 轮 |
| `-sessions` | 1..16；每会话同一时刻只执行一个 Run |
| `-sample` | 轮间采样最小间隔 10ms..1m；时长 / 间隔不超过 250。报告最多 256 个样本，多余周期样本计入 `periodic_samples_omitted` |
| `summary.json` / stdout | Run、尝试、工具、流与 hook 计数；每个样本的实际 elapsed、GC 堆、累计分配、goroutine 和状态逻辑长度 |
| `heap-before.pprof` / `heap-after.pprof` | 装配后与保留期清理后的采样堆剖面 |
| `allocs.pprof` | 从进程启动到最终边界的累计采样分配，包含装配、采样和此前 profile 写入开销，不含最终 JSON 序列化 |

每 Run 的模型请求上限为 4、期限 5s，最多一次纯工具调用。三种结局交错执行；预算场景只授予 3 次请求。Observe 一半提前关闭、一半不消费，结束后全部关闭；hooks 独立异步接收。命令总期限 15 分钟，失败返回非零并尽量输出失败报告。`Ctrl+C` 停止继续工作，已知 Run 会在有界清理上下文中取消和等待；系统强杀不能保证执行退出清理。

工作负载总是在另一个临时目录，正常和受控失败时删除；`-output` 中的报告和 profiles 保留，由调用者清理。命令拒绝覆盖已有目录。JSON 不含消息、工具参数或凭据；pprof 只保存采样栈与分配统计，可能包含构建时的源码路径。

`HeapAlloc` 是轮间主动 GC 后的当前堆；`TotalAlloc` 从进程启动累计，二者不能互换。保留期内的 Run 结果有意占用内存，结束时等待固定 2s 保留期后，用同 RunID 的冲突 Start 触发惰性清理，并确认未派发模型。磁盘历史和 checkpoint 仍保留到临时目录删除；`MaxHistoryBytes` 只限制下一轮输入窗口。文件逻辑长度不包含目录元数据和实际分配块，也不是全局配额。

短时曲线、goroutine 计数及采样剖面只能支持本次场景的观察，不能证明无泄漏、所有故障下不重放或生产稳定性。工具无外部副作用，未测试在途进程恢复。实际样本与复跑范围见 [资源压力基线](../specs/resource-soak-baseline.md)。

比较读取实现时可固定 `-rounds 192 -sessions 4 -interval 100ms -sample 1m`，让前后都完成 768 Run；固定时长会因速度变化产生不同工作量。增长历史的读取分配测量见 [会话读取基准](../specs/session-read-benchmark.md)。
