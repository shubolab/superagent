package durable

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
)

func BenchmarkDurableRecord(b *testing.B) {
	if !Supported {
		b.Skip("local recovery is unavailable")
	}
	for _, size := range []int{1 << 10, 64 << 10, 1 << 20} {
		record := receiptRecord{
			Key: contract.ReceiptKey{Runner: "runner", Subject: "subject", RunID: "run", CallID: "call", Tool: "search"},
			Result: &contract.ToolResult{RunID: "run", CallID: "call", State: contract.ToolExecutionKnown,
				Completion: &contract.ToolCompletion{Outcome: contract.ToolSucceeded, Content: strings.Repeat("x", size)}},
		}
		encoded, err := json.Marshal(record)
		if err != nil {
			b.Fatal(err)
		}
		for _, operation := range []string{"Read", "Commit"} {
			b.Run(fmt.Sprintf("%s/content=%d", operation, size), func(b *testing.B) {
				path := filepath.Join(b.TempDir(), "receipt")
				if _, err := Write(path, record); err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				b.SetBytes(int64(len(encoded)))
				for b.Loop() {
					if operation == "Read" {
						var restored receiptRecord
						if err := Read(path, &restored); err != nil {
							b.Fatal(err)
						}
						if restored.Result == nil || restored.Result.Completion == nil || len(restored.Result.Completion.Content) != size || restored.Key != record.Key {
							b.Fatal("incorrect restored record")
						}
					} else if renamed, err := Write(path, record); err != nil || !renamed {
						b.Fatalf("commit: renamed=%v, err=%v", renamed, err)
					}
				}
				b.ReportMetric(float64(len(encoded)), "record-B/op")
			})
		}
	}
}
