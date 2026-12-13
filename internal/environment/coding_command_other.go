//go:build !darwin && !linux

package environment

import "github.com/shubolab/superagent/internal/contract"

func (c *codingCall) command([]string) (string, []contract.ArtifactRef, error) {
	return "", nil, contract.ErrAccessDenied
}
