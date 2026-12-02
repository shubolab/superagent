package contract

import legacy "github.com/shubolab/superagent/internal/contract"

type (
	RunHook     = legacy.RunHook
	RunMetadata = legacy.RunMetadata
	RunOrigin   = legacy.RunOrigin
	RunPhase    = legacy.RunPhase
	RunFailure  = legacy.RunFailure
)

const (
	RunFresh                  = legacy.RunFresh
	RunRecovered              = legacy.RunRecovered
	RunRetainedTerminal       = legacy.RunRetainedTerminal
	RunActivated              = legacy.RunActivated
	RunFinished               = legacy.RunFinished
	RunRetained               = legacy.RunRetained
	RunRecoveryStorageFailure = legacy.RunRecoveryStorageFailure
	RunOwnershipLost          = legacy.RunOwnershipLost
)
