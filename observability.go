package superagent

import "github.com/shubolab/superagent/contract"

type (
	RunHook     = contract.RunHook
	RunMetadata = contract.RunMetadata
	RunOrigin   = contract.RunOrigin
	RunPhase    = contract.RunPhase
	RunFailure  = contract.RunFailure
)

const (
	RunFresh                  = contract.RunFresh
	RunRecovered              = contract.RunRecovered
	RunRetainedTerminal       = contract.RunRetainedTerminal
	RunActivated              = contract.RunActivated
	RunFinished               = contract.RunFinished
	RunRetained               = contract.RunRetained
	RunRecoveryStorageFailure = contract.RunRecoveryStorageFailure
	RunOwnershipLost          = contract.RunOwnershipLost
)
