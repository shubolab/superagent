# Run metadata hook contract

Public API: `contract.RunHook`, `RunMetadata`, `RunOrigin`, `RunPhase`, `RunFailure`; root SDK aliases expose identical types. `RunnerConfig.RunHook` is runtime-only (`json:"-"`); nil disables allocation/dispatch. `RunHookBuffer >= 0`; zero selects 64 pending notifications. No new dependency or persistent format.

## Emission boundaries

| Local attachment | Origin | Phases |
| --- | --- | --- |
| Newly admitted volatile/durable Run | `fresh` | `activated`, `finished` |
| Acquired unfinished checkpoint | `recovered` | `activated`, `finished` |
| Loaded retained terminal checkpoint | `retained-terminal` | `retained` only |

Validation/admission errors and idempotent calls on an existing attachment emit nothing. Durable start emits only after the initial checkpoint write succeeds. Recovery does not imply any model call. Terminal checkpoint loading never calls generation. Repeat attachments on different Runner instances can report the same logical Run; these are local telemetry, not globally exactly-once events.

`At` is sampled at each boundary. `Elapsed` uses the local activation's monotonic clock through authoritative publication (including bounded cleanup) or earlier local checkpoint failure, excluding recovery downtime, hook queuing and callback execution. Retained reads have zero elapsed. `Step` is last known step. Usage is copied from committed cumulative usage (or the retained result), not estimated in-flight usage.

`publishFinishedLocked` captures metadata only after final checkpoint save, cleanup status, resource permit release and result publication. `failCheckpointLocked` instead captures a local activation failure before closing `done`; cleanup may run afterward without a second notification. Failed persistence/ownership never exports the in-memory result as success: `Outcome` and `Stop` stay empty, `Failure` is `recovery_storage` or `recovery_ownership_lost`. `Cleanup` describes only the then-known local status; empty on failure does not confirm cleanup, and no value guarantees persistence. `Wait`/Observe continue to expose the original joined error chain, unaffected by hooks.

## Dispatch and host obligations

- One lazily started worker per Runner, a fixed ring of `RunHookBuffer` metadata values, no per-Run/event worker or unbounded queue. Worker exits on empty queue. Nil hook creates neither ring nor lifecycle snapshots.
- Enqueue under runtime locks performs bounded memory work and never calls host code. Dispatch holds no runner/state/dispatcher lock. Different Runners may call a shared hook concurrently; one Runner serializes delivery in enqueue order. Received phases of a Run preserve order.
- Full ring drops the newest notification. The next callback attempt receives total `Dropped` since the previous dispatch attempt, even when the pending notification predates those drops. Any phase may be absent. A permanently blocked callback prevents later delivery/count visibility while retaining only one worker and the bounded ring.
- Delivery is best effort, asynchronous, without a flush/shutdown API. `Wait`, Observe, admission, budgets and cleanup never wait for callbacks. No persistence/replay/acknowledgment, no promise across process exit. Trace adapters must handle missing phases and include origin to avoid counting terminal reads as execution.
- Callbacks may call runner APIs, including `Wait` on activation and `Wait`/`Cancel` on finish, because business execution never waits for dispatch. Explicit host calls such as Cancel retain their normal semantics.
- Recover each callback panic without logging panic values or replacing business errors. Continue dispatch afterward. Host callback must return promptly, must not call `runtime.Goexit`, terminate the process, or create unbounded export work. Arbitrary host code cannot be forcibly cancelled safely.
- Payload contains identifiers, model ref, lifecycle phase, local timing, step, classified outcome/stop/failure, cleanup and copied usage only. No messages, tool arguments, continuation, credentials, raw error or request context. Host owns identifier hygiene and cardinality policies.

## Targeted validation

`runner/observability_test.go`: success; auth failure; cancel/deadline; Observe absence/close/context cancellation/overflow; idempotence; hook Wait/Cancel reentry; hook panic; immutable usage; concurrent runs; bounded blocked delivery/drop count/idle restart; unfinished/retained recovery without model replay; cleanup boundary; actual invalid checkpoint path and ownership failures; disabled hooks and invalid buffer. `BenchmarkRunHookDispatch` measures disabled/enabled lifecycle snapshot and bounded dispatch overhead under a no-op consumer; saturation may exercise drops.

`examples/observability` demonstrates root SDK aliases, explicit slog fields and host-owned waiting for this example's terminal log. Model/tool per-step telemetry and OpenTelemetry adapters are outside this contract.

Measured on Go 1.27.4, darwin/amd64, `-benchtime=500ms`: disabled 4.718 ns/op, 0 B/op, 0 allocs/op; enabled 644.4 ns/op, 240 B/op, 2 allocs/op. This synthetic benchmark reuses Run state and may saturate the ring; it measures snapshot/enqueue overhead, not guaranteed exporter throughput or end-to-end Run latency.
