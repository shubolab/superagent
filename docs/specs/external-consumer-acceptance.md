# Independent module consumer acceptance

Baseline: `a36277e`; 2026-12-02; Go 1.27.4, Darwin/amd64. `tests/consumer` is a separate module (`example.com/superagent-consumer`), requiring `github.com/shubolab/superagent v0.0.0` with `replace => ../..`. The placeholder version is not a published release. `GOWORK=off` prevents a workspace from supplying accidental dependencies; `-mod=readonly` requires its own committed `go.mod`/`go.sum` to be complete. Root module files are unchanged.

## Executed scenario

`TestPublicHostAssemblyAndSessionReopen` imports the root SDK plus standard library only. Its custom adapter implements the public factory client interface; the factory opens one client without generating. There are no direct imports of `internal` or repository fixture packages. Transitive SDK implementation imports remain normal dependencies.

| Boundary | Assertion |
| --- | --- |
| Caller authorization | An ungranted caller is rejected before any model request |
| Factory and policies | One pre-stream rate-limit rejection, one tool batch, one final reply; exactly 3 generation calls under the original budget, 1 tool invocation, cumulative Usage 3 input / 2 output tokens |
| Tools | Public bounded search reads only its temporary authorized workspace; the public local receipt journal wraps the counting decorator so durable sessions can query receipts |
| Observe / hooks | Complete logical lifecycle and tool events; two fresh metadata phases agree with authoritative result and usage; retries do not create a second Run |
| Reassembly / persistence | A second factory, runner and client reopen the same pending session; Recover preserves RunID and full Result, emits retained-terminal metadata, and makes zero new generation/tool calls |
| Session commit | Commit and repeat commit produce one receipt/version; ReadTurn and a newly opened Snapshot equal the original terminal delta; pending clears |
| Cancel / cleanup | Close an Observe subscription, then Cancel a separately held Run; Wait reports Cancelled; the stream is context-cancellable; repeated factory Close calls close its provider once |

## Checks

```sh
GOPROXY=off GOSUMDB=off ./scripts/check-consumer.sh all
```

Passed: vet, ordinary test and race test; ShellCheck and `git diff --check`. The same script was also executed by absolute path from `/tmp`. A temporary fake Go executable returning a nonzero vet status confirmed that failure status reaches the script caller; an unknown mode is rejected. No test sources are changed for these shell checks.

The script resolves its own repository root, checks the version pinned by `scripts/go-version.sh`, resets `GOENV`, `GOWORK`, `GOFLAGS`, `GOOS`/`GOARCH`, disables live/eval switches, and uses a 90-second package timeout. It does not force `GOPROXY=off`: a fresh CI machine may download declared dependencies. The offline run above used existing caches. Tests themselves do not read provider credentials or create a network client; `consumer.invalid` is only parsed as a custom factory connection label.

This checks current source consumption, not remote module retrieval, third-party adoption, long-running service shutdown, or cross-process crash recovery. The reassembly fixture stays in one process and only recovers an already persisted terminal result. Existing process-recovery fixtures retain responsibility for crash boundaries. There is no compatibility migration or new persistent format. Full integrated checks belong to the parent task.
