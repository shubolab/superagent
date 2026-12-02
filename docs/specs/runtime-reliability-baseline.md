# 并发、恢复可靠性与会话性能基线

2026-12-02；本地 `main` 基线 `cbbe3616e360bfd385e706066f9e5554719b9e47`。只使用当前 API/存储格式，不依赖新增 hooks/retry，不改生产代码。

## 验收边界

| 新增入口 | 场景与不变量 | 默认资源边界 |
| --- | --- | --- |
| `tests/sdk/TestReliabilityConcurrentSessionWaves` | 公开 SDK、同一 client/主体的 6 个独立会话；每轮先占满 3 个调度槽。重开句柄重试原请求保留 RunID；改输入为 `ErrStartConflict`，另一 RunID 为 `ErrSessionBusy`。关闭/不消费 Observe 与成功/取消交错；3 个 Wait 返回一致终态，2 个并发 CommitRun 返回同一 receipt，ReadTurn 与原始终态 delta 一致，pending 清空。每个意图只发 1 次模型，模型流峰值恰为 3 | 3 轮、18 Run；队列 6、单 Run/排队上限各 15s；上下文 4min，命令另设总超时。`SUPERAGENT_RELIABILITY_WAVES=1..32` 可加长 |
| `tests/sdk/TestReliabilitySessionGrowthBoundary` | 提交 8 轮后，900 B 历史窗口只保留完整后缀，首轮仍可 ReadTurn。24 个并发新意图均为 `ErrSessionCapacity`，不派发模型、不留下 pending，逻辑文件数/总长度不增加 | 8 轮、每轮 256 B 模型答案；24 次拒绝；上下文 8s |
| `sdk/TestReliabilityRecoveryBenchmarkFixtures` | 对下面两种真实子进程恢复 fixture 执行相同正确性检查；使用既有 `TestStageCSessionChild` 源进程和 receipt 故障屏障 | 每场景一个独立临时目录；进程上限 15s，子进程 SDK 上下文 10s |

已有单次观察隔离、FIFO/队列超时、多个进程故障点用例继续负责其原有边界；新增测试侧重公开 API 的多轮组合及可测量的容量拒绝。用第二次模型 Recv 进入信号确认超大 delta 已发布，再取消 Run，观察溢出断言不依赖 sleep。

全部 fixture 为本地确定性模型/工具，不读 API Key、不访问外部网络；进程必 Wait/终止，临时目录由测试清理。每次基准迭代也删除自己的状态，避免随 `b.N` 积累磁盘记录。

## 基准计时与正确性

| 基准 | 计时范围 | 排除项与检查 |
| --- | --- | --- |
| `BenchmarkSessionTurnCommit/history=0,8` | 同进程的一次公开 SDK `NewRunID → Start → Wait → CommitRun → Snapshot`，含本地 checkpoint、session 编码/同步和结果检查 | 每次新建 client/临时目录；预置 0 或 8 轮历史不计时。每轮 user/assistant 各 128 B；窗口 32 KiB；模型检查完整历史消息数，检查原 RunID、Succeeded、receipt 版本和快照。是会话操作基准，不称为重启恢复 |
| `BenchmarkSessionProcessRecovery/receipt` | 启动全新测试二进制进程、组装 runner/client、打开 session、Recover、Wait、CommitRun、重复提交、ReadTurn/pending 检查、proof 文件 Sync、进程退出 | 源进程完成真实 `NewLocalReceiptTool` journal 提交，在回执交付 runner 前的既有屏障被 Kill；源准备/杀进程/父进程复核不计时。复核源/目标 PID 不同、原 RunID、模型日志恰为原 step 1 与新 step 2、一次原 receipt 查询、一次原工具调用、文件效果严格为一行 `saved:c1`，恢复结果保留原已知工具结果 |
| `BenchmarkSessionProcessRecovery/terminal` | 与上项相同的目标进程恢复/可信终态提交路径 | 源进程正常退出前完成 Wait，尚未 CommitRun。新进程保留原 RunID、原消息和答案，模型日志总计仍为 1；不发生工具调用。此项测进程退出后的终态恢复，不是崩溃中断模型重试 |

进程基准包含测试框架启动/退出、断言和证据日志的开销，不能称为 runner 独占恢复耗时。`-benchmem` 对进程项只计父进程启动/收集输出等分配，**不含目标子进程的 Go heap/RSS**；与同进程会话项不可直接比较内存成本。普通/race fixture 检查与基准共用相同准备、恢复和复核函数，不给基准另设弱化的正确性路径。

## 复跑

仓库根目录执行；均不运行 live/eval 测试。普通/race 的 shuffle seed 由 Go 输出，可用具体 seed 替换 `on` 重现顺序。

```sh
export PATH=/tmp/superagent-audit-toolchain/go/bin:$PATH
export GOTOOLCHAIN=local GOMAXPROCS=2
export SUPERAGENT_ANTHROPIC_LIVE=0 SUPERAGENT_ANTHROPIC_EVAL=0

go test -p=1 ./tests/sdk ./sdk -run '^TestReliability' -count=10 -shuffle=on -timeout=90s
go test -race -p=1 ./tests/sdk ./sdk -run '^TestReliability' -count=3 -shuffle=on -timeout=90s
go vet ./tests/sdk ./sdk

# 可选加长；每个 fixture 仍有限，不创建无限压力循环。
SUPERAGENT_RELIABILITY_WAVES=12 go test ./tests/sdk \
  -run '^TestReliabilityConcurrentSessionWaves$' -count=5 -shuffle=on -timeout=120s -v

# 与检查串行执行，避免本会话的 race/压力测试干扰采样。
go test -p=1 ./tests/sdk ./sdk -run '^$' \
  -bench '^(BenchmarkSessionTurnCommit|BenchmarkSessionProcessRecovery)$' \
  -benchmem -benchtime=300ms -count=5 -cpu=2 -timeout=180s
```

实跑：普通 10 次、race 3 次和 vet 均通过；另对最终恢复 fixture 做了定向普通/race 检查。加长命令 5 次均通过，每次 72 Run、峰值 3，总计 360 Run，测试体各 3.42–4.03s，包总耗时 19.186s。这些是有界验收记录，不是生产吞吐或可用性承诺。全量集成由父会话执行。

## 本次测量

环境：macOS 26.7.3 (25G342)，`Genuine Intel(R) CPU 0000 @ 2.40GHz`，6 物理/12 逻辑 CPU，16 GiB；本地 `/System/Volumes/Data` 文件系统。Go `go1.27.4 darwin/amd64`，`GOAMD64=v1`，`CGO_ENABLED=1`。共享开发环境，未隔离其他会话/后台负载，未清空 OS 缓存。包串行、`GOMAXPROCS=2`，无 race 的 5 个样本；各子基准内部顺序迭代。

下表各项独立取 5 样本中位数，括号为 ns/op 最小–最大；进程项分配量仅为父进程。

| 基准 | ns/op 中位数（范围） | B/op 中位数 | allocs/op 中位数 |
| --- | ---: | ---: | ---: |
| `SessionTurnCommit/history=0` | 47,715,197（47,115,874–59,728,744） | 173,957 | 934 |
| `SessionTurnCommit/history=8` | 47,994,052（46,011,402–48,468,101） | 572,329 | 2,424 |
| `SessionProcessRecovery/receipt` | 72,197,139（71,334,261–85,239,862） | 22,788 | 52 |
| `SessionProcessRecovery/terminal` | 37,821,144（36,736,106–38,017,282） | 22,770 | 52 |

容量场景首次实测：首轮 8 个普通文件、3,217 B；满 8 轮后 22 文件、28,981 B；24 次拒绝后仍为 22 文件、28,981 B。最终复核为 28,983 B，拒绝前后也相等；时间戳等编码长度可变，测试只比较同次拒绝前后，不把绝对字节数当阈值。快照均为 675 B，`FirstVersion=7`；版本 1 仍可读取。统计包含 root 下的 checkpoint、session、锁等普通文件，使用 `Stat.Size`，不含目录元数据/实际分配块数；不是磁盘配额或崩溃后的空间上限。

## 适用限制

- 只覆盖 darwin/linux 当前本地锁和文件同步实现；不模拟整机断电、远端供应商/工具、跨主机接管或不可信网络。receipt 路径只覆盖已确认 journal 的效果，不据此证明所有故障点的 exactly-once。
- `MaxHistoryBytes` 限制下一轮历史输入窗口，不能据此宣称持久历史被裁剪；本例旧轮仍在。`MaxTurns` 的拒绝边界及拒绝后的稳定文件大小，不证明结果过期后 checkpoint 自动删除，也不证明长期磁盘增长有全局上限。
- 未做长期 heap/RSS、保留对象或分配栈剖析。`B/op` 是计时区间的分配量，模型流计数是本 fixture 的活动资源计数；两者均不证明没有内存/协程泄漏。新 fixture/客户端、临时状态清理和 GC/文件缓存会影响样本。
- 样本量及工作负载有限；当前数值不能替代首批 `ReadCheckpoint` 的解码成本，也不能与它直接计算恢复倍率。不设置没有依据的性能阈值；比较需保留相同环境、计时范围和多个样本。
