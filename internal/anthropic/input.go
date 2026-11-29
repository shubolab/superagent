package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/shubolab/superagent/internal/contract"
)

// InputProfile describes a token meter for a single provider model.
type InputProfile struct {
	Limits      contract.ModelContextLimits
	Kind        contract.MeasurementKind
	Version     string
	CountTokens func(context.Context, []byte) (uint64, error)
	// UseProviderCount sends the same structured input to /v1/messages/count_tokens.
	// Set Kind to MeasurementExact and leave CountTokens unset.
	UseProviderCount bool
}

func (p InputProfile) valid() bool {
	if p.Limits.WindowTokens == 0 || strings.TrimSpace(p.Version) == "" {
		return false
	}
	if p.UseProviderCount {
		return p.Kind == contract.MeasurementExact && p.CountTokens == nil
	}
	return p.CountTokens != nil && (p.Kind == contract.MeasurementExact || p.Kind == contract.MeasurementEstimated)
}

type inputMeter struct {
	client  *Client
	modelID string
	profile InputProfile
}

func (c *Client) InputMeter(modelID string) contract.ModelInputMeter {
	profile, ok := c.profiles[modelID]
	if !ok {
		return nil
	}
	return inputMeter{client: c, modelID: modelID, profile: profile}
}

func (m inputMeter) ContextLimits() contract.ModelContextLimits { return m.profile.Limits }

func (m inputMeter) MeasureInput(ctx context.Context, req contract.ModelRequest) (contract.InputTokenMeasurement, error) {
	if err := ctx.Err(); err != nil {
		return contract.InputTokenMeasurement{}, err
	}
	encoded, err := m.client.encode(m.modelID, req)
	if err != nil {
		return contract.InputTokenMeasurement{}, err
	}
	count := m.profile.CountTokens
	if m.profile.UseProviderCount {
		count = m.client.countInput
	}
	tokens, err := count(ctx, bytes.Clone(encoded.body))
	if err != nil {
		return contract.InputTokenMeasurement{}, contract.ErrContextMeasurementUnavailable
	}
	return contract.InputTokenMeasurement{
		Tokens: tokens, Kind: m.profile.Kind, ProfileVersion: m.profile.Version,
		InputDigest: contract.InputDigest(m.modelID, m.profile.Version, encoded.body),
	}, nil
}

func (c *Client) countInput(ctx context.Context, body []byte) (uint64, error) {
	unavailable := contract.ErrContextMeasurementUnavailable
	var input messageRequest
	if err := json.Unmarshal(body, &input); err != nil {
		return 0, unavailable
	}
	input.Stream, input.MaxTokens = false, 0
	payload, err := json.Marshal(input)
	if err != nil {
		return 0, unavailable
	}
	response, err := c.post(ctx, c.countEndpoint, "application/json", payload)
	if err != nil {
		return 0, unavailable
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0, unavailable
	}
	const maxCountReply = 16 << 10
	data, err := io.ReadAll(io.LimitReader(response.Body, maxCountReply+1))
	var result struct {
		InputTokens *uint64 `json:"input_tokens"`
	}
	if err != nil || len(data) > maxCountReply || json.Unmarshal(data, &result) != nil || result.InputTokens == nil {
		return 0, unavailable
	}
	return *result.InputTokens, nil
}

func (c *Client) encode(modelID string, req contract.ModelRequest) (encodedRequest, error) {
	maxOutput := c.tokens
	if opts := req.Context; opts != nil {
		if _, ok := c.profiles[modelID]; !ok {
			return encodedRequest{}, contract.ErrContextMeasurementUnavailable
		}
		if opts.MaxOutputTokens == 0 || opts.MaxOutputTokens > c.tokens {
			return encodedRequest{}, contract.ErrContextInputChanged
		}
		maxOutput = opts.MaxOutputTokens
	}
	return c.requestBody(modelID, maxOutput, req)
}
