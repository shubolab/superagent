package runner

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shubolab/superagent/internal/contract"
	"github.com/shubolab/superagent/internal/durable"
)

func BenchmarkReadCheckpoint(b *testing.B) {
	if !durable.Supported {
		b.Skip("local recovery is unavailable")
	}
	for _, turns := range []int{1, 64, 1024} {
		b.Run(fmt.Sprintf("turns=%d", turns), func(b *testing.B) {
			id := runIdentity{Runner: "runner", Subject: "subject", ID: "run"}
			req := contract.StartRequest{ID: id.ID, Model: "chat", Recoverable: true, Input: contract.UserMessage{Text: "start"}}
			digest, err := durable.Digest(req)
			if err != nil {
				b.Fatal(err)
			}
			budget := limits{Timeout: time.Hour, ModelRequests: 2048, ModelInput: 32 << 20, Output: 1 << 20}
			record := checkpoint{
				Format: 1, Identity: id, Request: req, RequestDigest: digest, BindingVersion: "v1",
				Deadline: time.Unix(1800000000, 0).UTC(), ReconcileTimeout: time.Second,
				Budget: budget, Balance: budget, Step: uint32(turns + 1), ModelInFlight: true,
				Messages: []contract.Message{{User: &req.Input}},
			}
			for range turns {
				record.Messages = append(record.Messages,
					contract.Message{Assistant: &contract.AssistantMessage{Text: strings.Repeat("a", 128)}},
					contract.Message{User: &contract.UserMessage{Text: strings.Repeat("u", 128)}},
				)
			}
			path := filepath.Join(b.TempDir(), "run")
			if _, err := durable.Write(path, record); err != nil {
				b.Fatal(err)
			}
			encoded, err := json.Marshal(record)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(encoded)))
			for b.Loop() {
				restored, err := readCheckpoint(path, id)
				if err != nil {
					b.Fatal(err)
				}
				if len(restored.Messages) != 2*turns+1 || restored.Step != record.Step {
					b.Fatal("incorrect restored checkpoint")
				}
			}
			b.ReportMetric(float64(len(encoded)), "record-B/op")
		})
	}
}
