package contract

import "time"

// RunHook receives metadata independently of Observe. Nil disables hooks.
// Calls are serialized per Runner, may be concurrent across Runners, and are made
// outside runner locks. Delivery is asynchronous and best effort: Wait does not
// wait for hooks. RunHookBuffer bounds pending notifications (zero selects 64).
// A full buffer drops new notifications. Hooks must return promptly and bound
// any host buffering. A blocked hook delays only telemetry; a panic is recovered
// without changing results. Hooks may reenter runner APIs, including Wait/Cancel.
// No request context is supplied. Hooks must not call runtime.Goexit.
type RunHook func(RunMetadata)

type RunOrigin string

const (
	RunFresh            RunOrigin = "fresh"
	RunRecovered        RunOrigin = "recovered"
	RunRetainedTerminal RunOrigin = "retained-terminal"
)

type RunPhase string

const (
	RunActivated RunPhase = "activated"
	RunFinished  RunPhase = "finished"
	RunRetained  RunPhase = "retained"
)

// RunFailure classifies a failed local activation without exposing error text.
// It is separate from Outcome: a storage failure has no authoritative Result.
type RunFailure string

const (
	RunRecoveryStorageFailure RunFailure = "recovery_storage"
	RunOwnershipLost          RunFailure = "recovery_ownership_lost"
)

// RunMetadata contains no messages, tool arguments, credentials or raw errors.
// Run/subject/model references are host-controlled identifiers. Usage is a copy.
// Elapsed covers local activation through result publication or checkpoint
// failure, excluding hook time and recovery downtime. Checkpoint failure can
// precede cleanup. Retained reads have zero Elapsed and no activation.
// Activated does not assert that a model request occurred. Step is the last known
// step; usage contains only committed model usage, which may be incomplete.
type RunMetadata struct {
	Runner  RunnerRef
	Subject SubjectID
	RunID   RunID
	Model   ModelRef
	Origin  RunOrigin
	Phase   RunPhase
	At      time.Time
	Elapsed time.Duration
	Step    uint32
	Outcome RunOutcome
	Stop    StopCode
	Failure RunFailure
	Cleanup CleanupStatus // Local status; may be unconfirmed when Failure is set.
	Usage   *Usage
	// Dropped counts notifications lost to a full buffer since the previous delivery.
	Dropped uint64
}
