# Runtime fuzz 与性能基线

2026-12-02；代码基于 `5b40fcc`。仅覆盖当前存储格式，不设性能回归阈值。

## 不变量与资源边界

| 目标 | 检查 | 单次输入上限 |
| --- | --- | --- |
| `FuzzStreamWire` | 分片 SSE 不崩溃；预算不回绕；预览与最终文本一致；工具参数为完整对象、ID 唯一；完成后 EOF | wire 64 KiB，输出预算 1–8192 B，读取分片 1–127 B |
| `FuzzStreamCompletion` | 已知有效文本/工具回复在预算内完成；无效参数或超预算不能完成；任意严格前缀不能完成 | payload 4096 B，预算 0–8192 B；UTF-8 规范化后生成有限 SSE |
| `FuzzDurableRecord` | 原始损坏记录不崩溃；成功读取必须为完整单个 JSON；当前 receipt 往返一致；pending 不返回完成 receipt；错指纹、截断、尾缀和内外层未知字段被拒绝 | 原始输入 8 KiB，派生记录有界；仅临时普通文件，无工具执行/网络/锁等待 |

33 个显式种子包含有效文本/工具/receipt、非法 UTF-8、错误事件/index、无终止帧、不完整对象和尾随内容。另以固定测试验证单行/累计 SSE 帧上限，以及 32 MiB + 1 B 存储读取拒绝、超限写入不替换旧记录且无临时文件残留。大记录仅在固定测试分配，不进入每次 fuzz 迭代。不支持本地恢复的平台跳过 receipt fuzz 和存储/恢复基准。

## 复跑

在仓库根目录执行；工具链路径可替换为同版本 Go 的路径。

```sh
export PATH=/tmp/superagent-audit-toolchain/go/bin:$PATH
export GOTOOLCHAIN=local GOMAXPROCS=2
export SUPERAGENT_ANTHROPIC_LIVE=0 SUPERAGENT_ANTHROPIC_EVAL=0

go test ./internal/anthropic ./internal/durable ./runner -count=1 -timeout=90s

go test ./internal/anthropic -run='^$' -fuzz='^FuzzStreamWire$' -fuzztime=10s -parallel=2 -timeout=45s
go test ./internal/anthropic -run='^$' -fuzz='^FuzzStreamCompletion$' -fuzztime=10s -parallel=2 -timeout=45s
go test ./internal/durable -run='^$' -fuzz='^FuzzDurableRecord$' -fuzztime=10s -parallel=2 -timeout=45s

go test -p=1 ./internal/anthropic ./internal/durable ./runner \
  -run='^$' -bench='^(BenchmarkStreamText|BenchmarkDurableRecord|BenchmarkReadCheckpoint)$' \
  -benchmem -benchtime=300ms -count=3 -cpu=2 -timeout=120s
```

实跑：三个包普通测试/种子通过；三个 fuzz 目标均通过，Go 报告执行数依次为 106,823 / 53,611 / 922。执行数受本机 fuzz 缓存、文件同步和共享负载影响，不作为覆盖率或性能结论。全量及 race 验收由父会话统一执行。

## 首份微基准

机器报告：macOS 26.7.3 (25G342)，`Genuine Intel(R) CPU 0000 @ 2.40GHz`，6 物理/12 逻辑 CPU，16 GiB 内存，本地 `/System/Volumes/Data`。Go `go1.27.4 darwin/amd64`，`GOAMD64=v1`，`CGO_ENABLED=1`。共享开发环境，未隔离后台负载或清空 OS 文件缓存；命令限制包串行、`GOMAXPROCS=2`，各子基准单循环执行。

- `StreamText`：256 / 4096 / 65536 B ASCII 文本，最多 1024 B 每个 delta；包含新建 stream、SSE/JSON 解析、聚合、结果检查和关闭，fixture 构建不计时。
- `DurableRecord`：1 KiB / 64 KiB / 1 MiB 内容的当前 receipt。`Read` 重复打开同一文件并严格解码，通常命中缓存；`Commit` 包含 JSON 编码、临时文件写入、文件 Sync、rename、目录 Sync。
- `ReadCheckpoint`：1 / 64 / 1024 轮，每轮 assistant/user 各 128 B，另有起始 user，共 `2*turns+1` 条消息；包含文件读取、解码、历史/预算/位置校验和请求摘要验证，不含执行恢复、锁竞争或远程协调。

下表为三次样本的各指标中位数，括号为 ns/op 最小–最大；wire/record B 为实际编码输入大小，`B/op` 为分配字节，`allocs/op` 为分配次数。原生输出另报告按编码输入大小计算的 MB/s。

| 基准 | wire/record B | ns/op 中位数 (范围) | B/op 中位数 | allocs/op 中位数 |
| --- | ---: | ---: | ---: | ---: |
| `StreamText/text=256` | 814 | 11,674 (11,647–11,841) | 9,164 | 41 |
| `StreamText/text=4096` | 4,999 | 31,306 (31,188–31,848) | 49,581 | 60 |
| `StreamText/text=65536` | 73,339 | 378,570 (377,726–378,993) | 692,909 | 430 |
| `DurableRecord/Read/content=1024` | 1,324 | 54,069 (53,302–54,248) | 9,453 | 25 |
| `DurableRecord/Commit/content=1024` | 1,324 | 5,536,618 (5,525,698–5,549,867) | 3,616 | 19 |
| `DurableRecord/Read/content=65536` | 65,836 | 329,022 (323,470–368,453) | 475,377 | 42 |
| `DurableRecord/Commit/content=65536` | 65,836 | 5,185,231 (5,173,692–5,188,455) | 77,031 | 19 |
| `DurableRecord/Read/content=1048576` | 1,048,876 | 3,902,848 (3,858,561–3,921,539) | 7,483,303 | 63 |
| `DurableRecord/Commit/content=1048576` | 1,048,876 | 7,404,566 (7,384,593–7,429,086) | 1,083,120 | 19 |
| `ReadCheckpoint/turns=1` | 1,482 | 74,652 (73,051–74,671) | 10,201 | 35 |
| `ReadCheckpoint/turns=64` | 22,399 | 279,273 (277,334–280,044) | 152,195 | 305 |
| `ReadCheckpoint/turns=1024` | 341,121 | 3,245,749 (3,212,915–3,289,331) | 2,250,974 | 4,173 |

这些微基准不能代表生产吞吐、供应商延迟或完整故障恢复耗时。文件缓存、存储同步语义、GC 池和共享负载会影响结果；后续比较应保留多个样本并使用相同机器、Go 版本和命令。本次三样本仅作首份观察基线，不据此设任意性能阈值。
