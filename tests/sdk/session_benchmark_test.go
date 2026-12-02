//go:build darwin || linux

package superagent_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/shubolab/superagent"
)

// Fresh fixture per iteration bounds retained results and on-disk state. Fixture
// assembly and committed history preparation are excluded from time/allocations.
func BenchmarkSessionTurnCommit(b *testing.B) {
	for _, history := range []int{0, 8} {
		b.Run(fmt.Sprintf("history=%d", history), func(b *testing.B) {
			b.StopTimer()
			base := b.TempDir()
			ctx := context.WithValue(b.Context(), callerKey{}, superagent.SubjectID("alice"))
			for range b.N {
				root, err := os.MkdirTemp(base, "iteration-")
				if err != nil {
					b.Fatal(err)
				}
				calls := 0
				client := reliabilityClient(b, root, modelFunc(func(_ context.Context, req superagent.ModelRequest) (superagent.ModelStream, error) {
					if len(req.Messages) != 2*calls+1 {
						return nil, fmt.Errorf("history messages=%d, expected %d", len(req.Messages), 2*calls+1)
					}
					calls++
					return scripted(completed(strings.Repeat("a", 128))), nil
				}), nil)
				s := reliabilitySession(b, ctx, client, root, "bench", uint64(history+1), 32<<10)
				turn := func(version int) {
					req := request(s.NewRunID())
					req.Input.Text = strings.Repeat("u", 128)
					run, err := s.Start(ctx, req)
					if err != nil {
						b.Fatal(err)
					}
					result, err := run.Wait(ctx)
					if err != nil || result.RunID != req.ID || result.Outcome != superagent.Succeeded {
						b.Fatalf("terminal=%+v: %v", result, err)
					}
					receipt, err := s.CommitRun(ctx, req.ID)
					if err != nil || receipt.RunID != req.ID || receipt.Version != uint64(version) || receipt.Digest == "" {
						b.Fatalf("commit=%+v: %v", receipt, err)
					}
				}
				for version := 1; version <= history; version++ {
					turn(version)
				}
				b.StartTimer()
				turn(history + 1)
				snapshot, err := s.Snapshot(ctx)
				if err != nil || snapshot.Version != uint64(history+1) || len(snapshot.Messages) != 2*(history+1) || calls != history+1 {
					b.Fatalf("snapshot=%+v calls=%d: %v", snapshot, calls, err)
				}
				b.StopTimer()
				if err := os.RemoveAll(root); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
