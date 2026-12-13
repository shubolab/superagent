package session

import (
	"errors"
	"os"

	"github.com/shubolab/superagent/internal/contract"
	run "github.com/shubolab/superagent/runner"
	api "github.com/shubolab/superagent/session"
)

// PrepareCommit checks the published receipt or seals the original result. Callers hold the index lock.
func (s *Store) PrepareCommit(idx Index, id contract.RunID, result *contract.Result) (Turn, bool, error) {
	if receipt, ok := idx.Receipt(id); ok {
		if err := matchResult(receipt, result); err != nil {
			return Turn{}, false, err
		}
		return Turn{Receipt: receipt}, true, s.Sync()
	}
	pending, err := idx.Awaiting(id)
	if err != nil {
		return Turn{}, false, err
	}
	turn, err := s.ReadSealed(idx, id)
	if err == nil {
		return turn, false, matchResult(turn.Receipt, result)
	}
	if !errors.Is(err, os.ErrNotExist) || result == nil {
		return Turn{}, false, err
	}
	if !ValidResult(pending, *result) {
		return Turn{}, false, ErrContent
	}
	digest, err := api.ResultDigest(result.Outcome, result.Messages, result.Stop)
	if err != nil {
		return Turn{}, false, ErrContent
	}
	turn = Turn{
		Receipt: Receipt{RunID: id, Version: idx.Version + 1, Digest: digest},
		Scope:   s.scope, RequestDigest: pending.RequestDigest, Outcome: result.Outcome, Stop: result.Stop, Messages: result.Messages,
	}
	return turn, false, s.write(s.turnPath(id), turn)
}

// ReadSealed validates a pending delta without syncing it or publishing its receipt.
func (s *Store) ReadSealed(idx Index, id contract.RunID) (Turn, error) {
	pending, err := idx.Awaiting(id)
	if err != nil {
		return Turn{}, err
	}
	turn, err := s.readSealedTurn(id)
	if err != nil {
		return Turn{}, err
	}
	if turn.Version != idx.Version+1 || turn.RequestDigest != pending.RequestDigest || !validTurn(pending, turn.Outcome, turn.Messages) {
		return Turn{}, ErrStorage
	}
	return turn, nil
}

// Publish advances the visible index to include an already sealed turn.
func (s *Store) Publish(idx Index, turn Turn) (Receipt, error) {
	pending, err := idx.Awaiting(turn.RunID)
	if err != nil {
		return Receipt{}, err
	}
	if turn.Version != idx.Version+1 {
		return Receipt{}, ErrVersion
	}
	if turn.Scope != s.scope || turn.RequestDigest != pending.RequestDigest {
		return Receipt{}, ErrContent
	}
	// A restart may have followed an uncertain seal. Confirm the existing directory entry first.
	if err := s.Sync(); err != nil {
		return Receipt{}, err
	}
	end, err := s.appendHistory(idx, turn)
	if err != nil {
		return Receipt{}, err
	}
	idx.Version = turn.Version
	idx.Receipts = append(idx.Receipts, turn.Receipt)
	idx.HistoryEnds = append(idx.HistoryEnds, end)
	idx.Pending = nil
	if err := s.Save(idx); err != nil {
		return Receipt{}, err
	}
	return turn.Receipt, nil
}

func matchResult(receipt Receipt, result *contract.Result) error {
	if result == nil {
		return nil
	}
	digest, err := api.ResultDigest(result.Outcome, result.Messages, result.Stop)
	if err != nil || result.RunID != receipt.RunID || digest != receipt.Digest {
		return ErrContent
	}
	return nil
}

// ValidResult checks that an original terminal result can supply the pending turn.
func ValidResult(pending Pending, result contract.Result) bool {
	return result.RunID == pending.Request.ID && ValidStop(result.Outcome, result.Stop) && validTurn(pending, result.Outcome, result.Messages)
}

// ValidStop checks the terminal outcome and its accompanying stop detail.
func ValidStop(outcome contract.RunOutcome, stop *contract.StopDetail) bool {
	switch outcome {
	case contract.Succeeded:
		return stop == nil
	case contract.Cancelled:
		return stop == nil || stop.Code == contract.StopCancelled
	case contract.TimedOut:
		return stop == nil || stop.Code == contract.StopDeadline
	case contract.ToolOutcomeUnknown:
		return stop == nil || (stop.Code == contract.StopToolUnknown && stop.CallID != "")
	case contract.BudgetExceeded, contract.Failed:
		return stop == nil || stop.Code != ""
	default:
		return false
	}
}

func validTurn(pending Pending, outcome contract.RunOutcome, messages []contract.Message) bool {
	if len(messages) == 0 || messages[0].User == nil || *messages[0].User != pending.Request.Input || !run.ValidHistory(messages) {
		return false
	}
	for i, message := range messages[1:] {
		if (message.User != nil && message.User.Text == "") || (message.Tool != nil && message.Tool.Result.RunID != pending.Request.ID) {
			return false
		}
		if message.Assistant != nil && len(message.Assistant.ToolCalls) == 0 {
			if i+2 < len(messages) && messages[i+2].User != nil {
				continue
			}
			return outcome == contract.Succeeded && i == len(messages)-2
		}
	}
	return outcome != contract.Succeeded
}
