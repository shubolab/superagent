package anthropic

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
)

func TestProviderMeterCountsTheGeneratedInput(t *testing.T) {
	var requests atomic.Int32
	sent := make(chan map[string]json.RawMessage, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/gateway/v1/messages/count_tokens" ||
			r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("anthropic-version") != apiVersion {
			t.Error("count endpoint, method, or authentication changed")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if requests.Add(1) != 1 {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		sent <- body
		_, _ = io.WriteString(w, `{"input_tokens":27}`)
	}))
	defer server.Close()
	client, err := New(server.URL+"/gateway", "fixture", Options{
		Authentication: AuthBearer, MaxOutputTokens: 256,
		InputProfiles: map[string]InputProfile{"native": {
			Limits: contract.ModelContextLimits{WindowTokens: 8192}, Kind: contract.MeasurementExact, Version: "provider-v1", UseProviderCount: true,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close(t.Context())
	req := contract.ModelRequest{
		Instruction: "workspace only", Messages: []contract.Message{{User: &contract.UserMessage{Text: "check"}}},
		Tools:   []contract.ModelTool{{Ref: "search", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		Context: &contract.ModelContextOptions{MaxOutputTokens: 128},
	}
	encoded, err := client.encode("native", req)
	if err != nil {
		t.Fatal(err)
	}
	meter := client.InputMeter("native")
	got, err := meter.MeasureInput(t.Context(), req)
	if err != nil || got.Tokens != 27 || got.Kind != contract.MeasurementExact ||
		got.InputDigest != contract.InputDigest("native", "provider-v1", encoded.body) {
		t.Fatalf("provider measurement = %+v, %v", got, err)
	}
	var expected map[string]json.RawMessage
	if err := json.Unmarshal(encoded.body, &expected); err != nil {
		t.Fatal(err)
	}
	delete(expected, "stream")
	delete(expected, "max_tokens")
	if sent := <-sent; !reflect.DeepEqual(sent, expected) {
		t.Fatalf("counted input differs from generation: %v", sent)
	}
	if _, err := meter.MeasureInput(t.Context(), req); !errors.Is(err, contract.ErrContextMeasurementUnavailable) || requests.Load() != 2 {
		t.Fatalf("missing count handling: %v, requests %d", err, requests.Load())
	}
}
