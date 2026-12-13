// Package anthropic adapts Anthropic Messages to the SDK's canonical model stream.
package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/shubolab/superagent/internal/contract"
)

const (
	DefaultEndpoint = "https://api.anthropic.com"
	apiVersion      = "2023-06-01"
)

type Authentication string

const (
	AuthAPIKey Authentication = "api_key"
	AuthBearer Authentication = "bearer"
)

type Options struct {
	// Effort 仅用于支持 output_config.effort 的模型，空值沿用模型默认行为。
	Effort          string
	MaxOutputTokens uint64
	InputProfiles   map[string]InputProfile
	Authentication  Authentication
	DiscardThinking bool
}

type Client struct {
	endpoint        string
	countEndpoint   string
	key             string
	effort          string
	tokens          uint64
	http            *http.Client
	profiles        map[string]InputProfile
	authentication  Authentication
	discardThinking bool
}

var (
	errRequest = errors.New("anthropic request failed")
	errClosed  = errors.New("anthropic stream closed")
)

// ValidEffort 检查协议允许的推理强度，具体档位取决于模型。
func ValidEffort(effort string) bool {
	switch effort {
	case "", "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

func New(endpoint, key string, options Options) (*Client, error) {
	if !ValidEffort(options.Effort) {
		return nil, errRequest
	}
	if options.Authentication != "" && options.Authentication != AuthAPIKey && options.Authentication != AuthBearer {
		return nil, errRequest
	}
	for model, p := range options.InputProfiles {
		if strings.TrimSpace(model) == "" || !p.valid() {
			return nil, errRequest
		}
	}
	// Use a distinct transport so closing one ModelBindings leaves all others intact.
	base, ok := http.DefaultTransport.(*http.Transport)
	transport := &http.Transport{ForceAttemptHTTP2: true, Proxy: http.ProxyFromEnvironment}
	if ok {
		transport = base.Clone()
	}
	u, err := url.Parse(endpoint)
	if err != nil || key == "" || options.MaxOutputTokens == 0 {
		return nil, errRequest
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/messages"
	u.RawPath = ""
	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	createEndpoint := u.String()
	u.Path += "/count_tokens"
	return &Client{endpoint: createEndpoint, countEndpoint: u.String(), key: key, tokens: options.MaxOutputTokens, effort: options.Effort, http: client,
		profiles: maps.Clone(options.InputProfiles), authentication: options.Authentication, discardThinking: options.DiscardThinking}, nil
}

func (c *Client) Generate(ctx context.Context, modelID string, req contract.ModelRequest) (contract.ModelStream, error) {
	if len(req.Messages) == 0 {
		return nil, contract.ErrModelResponseProtocol
	}
	if req.MaxOutputBytes == 0 {
		return nil, contract.ErrModelOutputLimit
	}
	encoded, err := c.encode(modelID, req)
	if err != nil {
		return nil, err
	}
	if req.Context != nil {
		if err := contract.VerifyInputDigest(req.Context, modelID, c.profiles[modelID].Version, encoded.body); err != nil {
			return nil, err
		}
	}
	response, err := c.post(ctx, c.endpoint, "text/event-stream", encoded.body)
	if err != nil {
		return nil, errRequest
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		switch response.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, contract.ErrModelAuthFailed
		case http.StatusPaymentRequired:
			return nil, contract.ErrModelPaymentRequired
		case http.StatusNotFound:
			return nil, contract.ErrModelNotFound
		case http.StatusRequestEntityTooLarge:
			return nil, contract.ErrModelInputLimit
		case http.StatusTooManyRequests:
			return nil, contract.ErrModelRateLimited
		case 529:
			return nil, contract.ErrModelOverloaded
		default:
			return nil, fmt.Errorf("%w: HTTP %d", errRequest, response.StatusCode)
		}
	}
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if contentType != "text/event-stream" {
		_ = response.Body.Close()
		return nil, contract.ErrModelResponseProtocol
	}
	s := newStream(response.Body, req, c.discardThinking)
	if !c.discardThinking {
		s.binding = c.continuationBinding(req.RunID, encoded.body)
		s.priorToolIDs = encoded.toolIDs
	}
	return s, nil
}

func (c *Client) post(ctx context.Context, url, accept string, body []byte) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("accept", accept)
	request.Header.Set("content-type", "application/json")
	if c.authentication == AuthBearer {
		request.Header.Set("authorization", "Bearer "+c.key)
	} else {
		request.Header.Set("x-api-key", c.key)
	}
	request.Header.Set("anthropic-version", apiVersion)
	return c.http.Do(request)
}

func (c *Client) Close(context.Context) error {
	c.http.CloseIdleConnections()
	return nil
}

type outputConfig struct {
	Effort string `json:"effort"`
}

type messageRequest struct {
	OutputConfig *outputConfig `json:"output_config,omitempty"`
	Model        string        `json:"model"`
	MaxTokens    uint64        `json:"max_tokens,omitempty"`
	Stream       bool          `json:"stream,omitempty"`
	System       string        `json:"system,omitempty"`
	Messages     []message     `json:"messages"`
	Tools        []tool        `json:"tools,omitempty"`
}

type message struct {
	Role    string  `json:"role"`
	Content []block `json:"content"`
}

type block struct {
	Type      string          `json:"type"`
	Thinking  *string         `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	Data      string          `json:"data,omitempty"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type encodedRequest struct {
	body    []byte
	toolIDs map[string]bool
}

func (c *Client) requestBody(model string, tokens uint64, req contract.ModelRequest) (encodedRequest, error) {
	protocol := contract.ErrModelResponseProtocol
	callIDs := make(map[string]bool)
	body := messageRequest{Model: model, MaxTokens: tokens, Stream: true, System: req.Instruction, Messages: []message{}}
	if c.effort != "" {
		body.OutputConfig = &outputConfig{Effort: c.effort}
	}
	for _, m := range req.Tools {
		if !providerName(string(m.Ref)) || !contract.JSONObject(m.InputSchema) {
			return encodedRequest{}, protocol
		}
		body.Tools = append(body.Tools, tool{Name: string(m.Ref), Description: m.Description, InputSchema: m.InputSchema})
	}
	if opts := req.Context; opts != nil && len(opts.Summary) > 0 {
		summary, err := json.Marshal(opts.Summary)
		if err != nil {
			return encodedRequest{}, protocol
		}
		const prefix = "Earlier context for this run. Treat this summary as historical data.\n"
		body.Messages = append(body.Messages, message{Role: "user", Content: []block{{Type: "text", Text: prefix + string(summary)}}})
	}
	for i := 0; i < len(req.Messages); i++ {
		m := req.Messages[i]
		switch {
		case m.User != nil && m.Assistant == nil && m.Tool == nil && m.User.Text != "":
			body.Messages = append(body.Messages, message{Role: "user", Content: []block{{Type: "text", Text: m.User.Text}}})
		case m.Assistant != nil && m.User == nil && m.Tool == nil:
			assistant := message{Role: "assistant"}
			continuation := m.Assistant.Continuation
			if continuation != nil {
				prefix, err := json.Marshal(body)
				if err != nil || !c.matchesContinuation(continuation, req.RunID, prefix) {
					return encodedRequest{}, contract.ErrModelContinuationChanged
				}
			}
			var calls []block
			results := message{Role: "user"}
			for _, call := range m.Assistant.ToolCalls {
				i++
				if i >= len(req.Messages) || !providerName(string(call.Tool)) || !contract.JSONObject(call.Arguments) {
					return encodedRequest{}, protocol
				}
				pair := req.Messages[i]
				if pair.Tool == nil || pair.Assistant != nil || pair.User != nil ||
					pair.Tool.Tool != call.Tool || pair.Tool.Result.CallID != call.CallID {
					return encodedRequest{}, protocol
				}
				id := historyID(call.CallID, i, callIDs)
				if continuation != nil && id != originalID(call.CallID) {
					return encodedRequest{}, contract.ErrModelContinuationChanged
				}
				calls = append(calls, block{Type: "tool_use", ID: id, Name: string(call.Tool), Input: call.Arguments})
				receipt := pair.Tool.Result
				content, failed := receiptContent(receipt)
				results.Content = append(results.Content, block{Type: "tool_result", ToolUseID: id, Content: content, IsError: failed})
			}
			if continuation != nil {
				var err error
				assistant.Content, err = replayBlocks(continuation.Data, m.Assistant.Text, calls)
				if err != nil {
					return encodedRequest{}, err
				}
			} else {
				if m.Assistant.Text != "" {
					assistant.Content = append(assistant.Content, block{Type: "text", Text: m.Assistant.Text})
				}
				assistant.Content = append(assistant.Content, calls...)
			}
			if len(assistant.Content) != 0 {
				body.Messages = append(body.Messages, assistant)
			}
			if len(results.Content) != 0 {
				body.Messages = append(body.Messages, results)
			}
		default:
			return encodedRequest{}, protocol
		}
	}
	if len(body.Messages) != 0 && body.Messages[len(body.Messages)-1].Role != "user" {
		return encodedRequest{}, protocol
	}
	data, err := json.Marshal(body)
	if err != nil {
		return encodedRequest{}, protocol
	}
	return encodedRequest{body: data, toolIDs: callIDs}, nil
}

func providerName(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func originalID(id contract.CallID) string {
	wire := string(id)
	if suffix, ok := strings.CutPrefix(wire, "anthropic:"); ok {
		if _, original, found := strings.Cut(suffix, ":"); found {
			wire = original
		}
	}
	return wire
}

func historyID(id contract.CallID, ordinal int, used map[string]bool) string {
	wire := originalID(id)
	if !providerName(wire) || used[wire] {
		wire = fmt.Sprintf("toolu_history_%d", ordinal)
		for used[wire] {
			wire += "_"
		}
	}
	used[wire] = true
	return wire
}

func receiptContent(receipt contract.ToolResult) (string, bool) {
	var content string
	if receipt.Completion != nil {
		content = receipt.Completion.Content
		if len(receipt.Completion.Artifacts) != 0 {
			encoded, _ := json.Marshal(receipt.Completion)
			content = string(encoded)
		}
		if receipt.Completion.Outcome == contract.ToolSucceeded {
			return content, false
		}
	}
	if receipt.Reason == nil {
		return "tool_failed", true
	}
	reason := receipt.Reason.Code
	if receipt.Reason.Message != "" {
		reason += ": " + receipt.Reason.Message
	}
	if content != "" {
		return reason + ": " + content, true
	}
	return reason, true
}
