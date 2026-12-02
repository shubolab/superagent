package anthropic

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
)

func TestGenerateRejectionClassificationDoesNotRetryInternally(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{
		{429, contract.ErrModelRateLimited}, {529, contract.ErrModelOverloaded},
		{401, contract.ErrModelAuthFailed}, {403, contract.ErrModelAuthFailed},
		{402, contract.ErrModelPaymentRequired}, {404, contract.ErrModelNotFound},
		{413, contract.ErrModelInputLimit}, {500, errRequest}, {502, errRequest}, {503, errRequest},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				http.Error(w, "private rejection body", tc.status)
			}))
			defer server.Close()
			client, err := New(server.URL, "fixture", Options{MaxOutputTokens: 16})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close(t.Context())
			stream, err := client.Generate(t.Context(), "native", contract.ModelRequest{
				Messages: []contract.Message{{User: &contract.UserMessage{Text: "hello"}}}, MaxOutputBytes: 1024,
			})
			if stream != nil || !errors.Is(err, tc.want) || requests.Load() != 1 {
				t.Fatalf("stream=%v err=%v requests=%d", stream, err, requests.Load())
			}
			if tc.status != 429 && tc.status != 529 && (errors.Is(err, contract.ErrModelRateLimited) || errors.Is(err, contract.ErrModelOverloaded)) {
				t.Fatalf("ambiguous failure classified as retryable: %v", err)
			}
		})
	}
}
