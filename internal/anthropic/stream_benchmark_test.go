package anthropic

import (
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
)

func BenchmarkStreamText(b *testing.B) {
	for _, size := range []int{256, 4096, 65536} {
		b.Run(fmt.Sprintf("text=%d", size), func(b *testing.B) {
			text := strings.Repeat("x", size)
			wire := textStreamFixture(text, 1024)
			b.ReportAllocs()
			b.SetBytes(int64(len(wire)))
			for b.Loop() {
				s := newStream(io.NopCloser(strings.NewReader(wire)), contract.ModelRequest{MaxOutputBytes: uint64(size)}, false)
				for {
					event, err := s.Recv()
					if err != nil {
						b.Fatal(err)
					}
					if event.Kind == contract.ModelCompleted {
						if event.Reply == nil || event.Reply.Text != text {
							b.Fatal("incorrect reply")
						}
						break
					}
				}
				if err := s.Close(); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(len(wire)), "wire-B/op")
		})
	}
}
