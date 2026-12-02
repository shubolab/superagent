# 会话读取增长基准

基线 `23cc27e`；2026-12-02，Go 1.27.4，Darwin/amd64，`GOMAXPROCS=2`。`internal/session/read_benchmark_test.go` 在固定 1 / 64 / 256 / 1024 轮已提交历史上测四个入口，每轮为一条用户消息和 512 B 文本答复。

| 入口 | 计入的读取工作 |
| --- | --- |
| `Store.Load` | 重新打开索引、解码、校验全部回执及偏移 |
| `Backend.LoadState` | 同上，返回 version / pending |
| `Backend.ReadTurn` | 加载索引并读取、验证最新完整一轮 |
| `Backend.ReadWindow` | 加载索引并选择 4096 B 内最长完整后缀 |

夹具使用当前 format=2 的真实索引与 JSONL，确定性 RunID、摘要和偏移；一次写入完整前缀后重开校验。准备位于 `b.Loop` 之前，不计入时间和分配，也不模拟逐次提交。普通测试另行核对 64 轮夹具的每个版本及完整窗口；基准每次检查返回的版本、回执或窗口身份，避免空读结果被计为成功。

使用仓库固定工具链，从仓库根目录复跑：

```sh
export GOTOOLCHAIN=local GOENV=off GOWORK=off GOFLAGS=-mod=readonly
export GOPROXY=off GOSUMDB=off GOMAXPROCS=2
export SUPERAGENT_ANTHROPIC_LIVE=0 SUPERAGENT_ANTHROPIC_EVAL=0
go test ./internal/session -run '^TestSessionReadBenchmarkFixture$' -count=1
go test ./internal/session -run '^$' -bench '^BenchmarkSessionHistoryRead$' \
  -benchmem -benchtime=200ms -count=5 -timeout=2m
```

依赖缓存需事先准备。使用同一基准源码、参数、Go 版本和平台比较实现前后；避免与测试、编译或压力工具同时运行。以下为五次基线的中位数，文件缓存已热。采样时有其他并行任务，因此时间只作本机观察，分配更适合本轮对照；这些值不作为 CI 绝对性能阈值。

| 历史轮数 | 入口 | µs/op | B/op | allocs/op |
| ---: | --- | ---: | ---: | ---: |
| 1 | Load | 58.1 | 2,626 | 20 |
| 1 | LoadState | 58.0 | 2,626 | 20 |
| 1 | ReadTurn | 128.8 | 7,012 | 41 |
| 1 | ReadWindow | 132.6 | 7,749 | 45 |
| 64 | Load | 250.5 | 86,777 | 251 |
| 64 | LoadState | 256.8 | 86,788 | 251 |
| 64 | ReadTurn | 342.8 | 91,290 | 274 |
| 64 | ReadWindow | 800.6 | 123,898 | 439 |
| 256 | Load | 832.0 | 371,967 | 994 |
| 256 | LoadState | 821.0 | 371,748 | 992 |
| 256 | ReadTurn | 936.9 | 376,436 | 1,017 |
| 256 | ReadWindow | 1,444.0 | 409,095 | 1,181 |
| 1024 | Load | 3,082.0 | 1,455,899 | 4,160 |
| 1024 | LoadState | 3,043.8 | 1,455,801 | 4,160 |
| 1024 | ReadTurn | 3,244.0 | 1,461,111 | 4,191 |
| 1024 | ReadWindow | 3,789.2 | 1,493,439 | 4,353 |

边界：测量不可变历史的当前进程读取，包含文件打开、索引校验和窗口反序列化，不含模型、工具、网络、提交 fsync、跨进程恢复或冷文件缓存。4096 B 只限制消息输入窗口，不限制索引长度、完整历史或磁盘占用。`B/op` 是累计分配而非存活堆；本基准不能证明无泄漏或生产吞吐。集成后的同夹具复测由主会话记录。
