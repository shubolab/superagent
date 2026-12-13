package runner

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shubolab/superagent/internal/contract"
	"github.com/shubolab/superagent/internal/durable"
)

// Steer 在同一把锁下接收本轮补充和决定工具派发，已开始的调用仍按原协议结算。
func (r *Runner) Steer(ctx context.Context, subject contract.SubjectID, id contract.RunID, text string) error {
	s, err := r.get(subject, id)
	if err != nil {
		return err
	}
	if !utf8.ValidString(text) || strings.TrimSpace(text) == "" {
		return contract.ErrInvalidRequest
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.runningLocked() {
		return contract.ErrInvalidRequest
	}
	// 按编码后的消息扣除输入空间，检查点需要同时保存过程消息和终态结果。
	if uint64(len(text)) > s.budget.ModelInput {
		return contract.ErrInvalidRequest
	}
	pending := append(s.steers, contract.UserMessage{Text: text})
	encoded, _ := json.Marshal(pending)
	if uint64(len(encoded)) > s.budget.ModelInput {
		return contract.ErrInvalidRequest
	}
	if d := s.checkpoint; d != nil {
		candidate := d.data
		candidate.Steers = nil
		candidate.Messages = slices.Clone(s.messages)
		for i := range pending {
			candidate.Messages = append(candidate.Messages, contract.Message{User: &pending[i]})
		}
		candidate.Result = &contract.Result{RunID: id, Messages: candidate.Messages}
		data, err := json.Marshal(candidate)
		if err != nil || len(data) > durable.MaxRecordBytes/2 {
			return contract.ErrInvalidRequest
		}
	}
	s.steers = pending
	s.saveLocked()
	return s.checkpointErr
}

func (s *state) applySteersLocked() {
	for i := range s.steers {
		s.messages = append(s.messages, contract.Message{User: &s.steers[i]})
	}
	s.steers = nil
}
