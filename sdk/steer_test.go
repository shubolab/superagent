package sdk

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shubolab/superagent/internal/contract"
)

func TestSteerBeforeReply(t *testing.T) {
	for _, mode := range []string{"text", "batch", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, root := sessionTestContext(t), t.TempDir()
			inflight, release := make(chan struct{}), make(chan struct{})
			var invoked atomic.Int32
			tool := deliveryTool(func(context.Context, contract.ToolRequest) (contract.ToolResult, error) {
				invoked.Add(1)
				return contract.ToolResult{}, nil
			})
			next := make(chan contract.ModelRequest, 1)
			model := deliveryModel(func(ctx context.Context, req contract.ModelRequest) (contract.ModelStream, error) {
				reply := &contract.ModelReply{Text: "updated", Finish: contract.ModelFinishStop}
				if req.Step == 1 {
					close(inflight)
					select {
					case <-release:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					reply.Text = "first"
					if mode == "batch" {
						reply.Finish = contract.ModelFinishToolCalls
						reply.ToolCalls = []contract.ModelToolCall{{Tool: "tool", CallID: "edit", Arguments: []byte("{}")}}
					}
				} else {
					next <- req
				}
				return &completionStream{reply}, nil
			})
			client := sessionTestClient(t, root, "steer", time.Minute, model, tool)
			s := openTestSession(t, ctx, client, root, "test")
			req := sessionRequest(s, "original")
			req.Tools = []contract.ToolRef{"tool"}
			run := startSessionRun(t, ctx, s, req)
			select {
			case <-inflight:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if !errors.Is(run.Steer(context.WithValue(ctx, sessionTestSubject{}, contract.SubjectID("other")), "oops"), contract.ErrRunNotFound) {
				t.Fatal("foreign user accepted")
			}
			if err := run.Steer(ctx, "read only"); err != nil {
				t.Fatal(err)
			}
			outcome := contract.Succeeded
			if mode == "cancel" {
				if err := run.Cancel(ctx); err != nil {
					t.Fatal(err)
				}
				outcome = contract.Cancelled
			}
			close(release)
			result := waitSessionRun(t, ctx, run, outcome)
			if invoked.Load() != 0 {
				t.Fatal("superseded tool ran")
			}
			if mode != "cancel" {
				second := <-next
				last := second.Messages[len(second.Messages)-1]
				if last.User == nil || last.User.Text != "read only" || result.Answer.Text != "updated" {
					t.Fatal(second)
				}
				if mode == "batch" && second.Messages[2].Tool.Result.Reason.Code != "user_requirements_changed" {
					t.Fatal(second)
				}
			}
			if run.Steer(ctx, "too late") == nil {
				t.Fatal("terminal run accepted steer")
			}
			commitSessionRun(t, ctx, s, run.ID(), 1)
			history := assertSessionVersion(t, ctx, s, 1, len(result.Messages))
			var prompts []string
			for _, m := range history.Messages {
				if m.User != nil {
					prompts = append(prompts, m.User.Text)
				}
			}
			if len(prompts) != 2 || prompts[0] != "original" || prompts[1] != "read only" {
				t.Fatal(prompts)
			}
		})
	}
}
