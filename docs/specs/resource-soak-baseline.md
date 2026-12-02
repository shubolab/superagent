# 离线资源压力基线

2026-12-02；基线 `a36277e`。新增 `cmd/soak`，不修改运行器或持久化格式。只使用公开 SDK，单个 Client 和固定会话集重用；每轮最多一个 worker / 会话，控制表只保存当前轮的 Run。

## 不变量与测量边界

- 成功、流建立后取消、请求预算耗尽按会话 / 轮次轮换。每个 Run 的 step 1 首次明确限流，第二次生成一次纯工具调用；step 2 首次明确过载，成功和取消场景再次建流，预算场景在重发前停止。请求数分别为 4 / 4 / 3，工具实际调用严格一次。
- 核对原 RunID、可信终态、停止码、每 Run 尝试数；`CommitRun` 重复提交回执一致，`ReadTurn` 与原结局一致，pending 清空。结束时每个已创建模型流恰好关闭一次，活动流为零。未发生外部工具效果，不能据此推广 exactly-once。
- 512 B Observe 缓冲接受 1024 B delta；一半订阅提前关闭，一半不消费，均不影响 Wait。回调及时返回，独立计数 finished 和可见丢弃；hook 计数只是遥测。给回调最多 1s 收尾机会，不模拟 flush 保证。
- 所有样本位于一轮全部 worker 收尾之后，主动 `runtime.GC`，采集 `MemStats`、goroutine 及状态目录内普通文件的 `Stat.Size`。最后等待 2s 保留期，再用同 ID 的直接 Start 与已持久化会话 checkpoint 冲突，触发内存过期 sweep；确认该探测未发模型请求。Client 在采样与 profile 写入期间保持存活。
- JSON 最多 256 样本；输出目录要求新建，工作负载另用临时目录；正常及受控错误删除状态，保留请求的报告 / profiles。每 Run 5s、全命令 15min 协作式期限；同步文件系统操作、OS 调度和强杀不承诺硬实时收尾。

## 复跑

```sh
export PATH=/tmp/superagent-audit-toolchain/go/bin:$PATH
export GOTOOLCHAIN=local GOMAXPROCS=2
export SUPERAGENT_ANTHROPIC_LIVE=0 SUPERAGENT_ANTHROPIC_EVAL=0
go test ./cmd/soak -count=1 -timeout=45s
go test -race ./cmd/soak -count=1 -timeout=60s
go vet ./cmd/soak
go build -o /tmp/superagent-soak ./cmd/soak
/tmp/superagent-soak -duration 90s -sessions 4 -interval 100ms -sample 10s \
  -output /tmp/superagent-soak-result -profile
go tool pprof -top -sample_index=inuse_space /tmp/superagent-soak-result/heap-after.pprof
go tool pprof -top -sample_index=alloc_space /tmp/superagent-soak-result/allocs.pprof
```

默认测试覆盖界限/歧义参数拒绝、3 会话 × 2 轮的真实持久化组合、duration 停止开始新轮、取消错误与临时目录清理、输出目录防覆盖、JSON 和 gzip profile 完整性。主会话负责最终全量集成验收。

## 真实本地样本

Go 1.27.4，darwin/amd64，`GOMAXPROCS=2`，按上面的 90s / 4 会话参数运行。共 192 轮 / 768 Run，成功、取消、预算停止各 256；2,816 次模型请求、768 次工具调用、1,280 个模型流均关闭，活动流归零，峰值 3。观察到 768 个 finished hook、0 个通知丢弃；不将它们视为交付保证。命令耗时 92.452s，正常停止并删除临时状态；无样本省略。

以下为实测字节数，elapsed 含装配；完整 [JSON 摘录和 pprof top 输出](resource-soak-sample.txt) 保留本次运行证据。

| elapsed (s) / 阶段 | 完成 Run | HeapAlloc | HeapObjects | TotalAlloc | 状态文件 / 逻辑长度 |
| --- | ---: | ---: | ---: | ---: | ---: |
| 0.072 / 装配 | 0 | 215,392 | 777 | 274,000 | 12 / 488 |
| 10.147 | 88 | 561,384 | 3,871 | 70,860,136 | 194 / 658,614 |
| 30.406 | 264 | 614,752 | 4,059 | 407,054,920 | 546 / 2,034,177 |
| 61.110 | 528 | 598,320 | 3,921 | 1,427,690,280 | 1,074 / 4,100,899 |
| 90.076 / 工作完成 | 768 | 570,816 | 3,892 | 2,962,345,760 | 1,554 / 5,980,036 |
| 92.119 / 保留期后 Start sweep | 768 | 397,256 | 2,272 | 2,963,814,832 | 1,554 / 5,980,036 |

所有采样点均为 3 个 goroutine；装配后的周期 HeapAlloc 在 561,384..614,768 B，最终 sweep 后降低 173,560 B。磁盘仍保留完整历史与 checkpoint，未随输入窗口或内存 sweep 缩小。这些数值仅支持本次短时场景的观察。

`alloc_space` 采样总计 2,877.40 MB，`internal/session.(*Store).Load` 累计 2,326.89 MB（80.87%）；`io.ReadAll`、JSON 解码与 slice 扩容占主要分配。它提示反复读取增长中的会话索引有优化空间；累计分配增长不能解释为存活堆泄漏。最终 `inuse_space` 只有约 1,024.34 kB 的粗粒度估计，集中于 runtime 与 JSON 类型缓存；采样剖面数值不直接等于 `MemStats.HeapAlloc`，不足以定位小对象泄漏。原始二进制、报告和 profiles 在验证可解析后已清理；仓库只保留文本证据。

## 适用限制

主动 GC 改变正常时序，样本包含工具自身的采样和统计分配，pprof 还使用标准统计采样率。`HeapAlloc` / `HeapObjects` 是 GC 后当前堆，`TotalAlloc` / alloc profile 是累计分配；均不等同 RSS。没有采样 OS RSS、FD、块分配、保留对象引用链或长期跨天数据。当前命令只有多会话并行与本地序列化/同步的负载，不测供应商网络、工具 I/O、进程崩溃恢复或跨主机接管。

Run 内存按保留期并在后续操作时惰性回收，完整历史与 checkpoint 不会跟随输入窗口自动删除；样本中的磁盘增长是预期持久化成本。临时状态清理仅是此工具的生命周期，不是 SDK 的全局存储配额。不能凭一次 90s 样本或 goroutine 回落声明无泄漏或生产可用性。

后续读取优化的[同工作量对照](community-session-read-integration.md#固定工作量对照)固定为 768 Run，累计分配减少 33.3%；[增长历史微基准](session-read-benchmark.md)另列出各历史尺寸的全部入口。上面的首份样本保留为优化前观察。
