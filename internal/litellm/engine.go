package litellm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// This file is the only place that knows how LiteLLM accepts and answers model
// calls. Replacing the forwarding engine means rewriting this package.

const (
	maxReplyBytes = 64 << 20
	maxEventBytes = 8 << 20
)

// Usage is token usage as reported by the inference service.
type Usage struct{ Input, CachedInput, Output, Reasoning int64 }

// Call is one chat completion. Fields holds already validated OpenAI fields.
type Call struct {
	RequestID string
	Model     string // the public name
	ModelDock string // ModelDock's name for the model, or empty for our own engine
	Stream    bool
	Fields    map[string]json.RawMessage
}

// CallError hides LiteLLM's message, which can contain upstream addresses.
type CallError struct {
	Status int    // 0 when no HTTP response was received
	Code   string // safe to log
}

func (e *CallError) Error() string {
	return fmt.Sprintf("engine call failed: %s (%d)", e.Code, e.Status)
}

// Engine sends model calls. It uses its own key, not the admin master key.
type Engine struct {
	client *Client
	key    string
	http   *http.Client
}

func NewEngine(baseURL, key string) (*Engine, error) {
	client, err := New(baseURL, key, 3*time.Second)
	if err != nil {
		return nil, err
	}
	if client.baseURL == nil || strings.TrimSpace(key) == "" {
		return nil, ErrNotConfigured
	}
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:        512,
		MaxIdleConnsPerHost: 512,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 5 * time.Second,
	}
	return &Engine{client: client, key: strings.TrimSpace(key), http: &http.Client{
		Transport:     transport, // deadlines come from the call's context
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (e *Engine) Ready(ctx context.Context) error {
	if probe := e.client.probe(ctx, "/health/liveliness"); !probe.Healthy {
		return &CallError{Status: probe.StatusCode, Code: probe.ErrorCode}
	}
	return nil
}

func (e *Engine) send(ctx context.Context, call Call) (*http.Response, error) {
	model := call.Model
	if call.ModelDock != "" {
		model = modelDockPrefix + call.ModelDock
	} else if strings.HasPrefix(model, modelDockPrefix) {
		// A model with such a name would silently leave for ModelDock.
		return nil, &CallError{Code: "reserved_model_name"}
	}
	fields := make(map[string]any, len(call.Fields)+5)
	for name, value := range call.Fields {
		fields[name] = value
	}
	fields["model"] = model
	fields["stream"] = call.Stream
	// Where a request may run is decided before it gets here, so the engine must
	// never move it to another model group, such as from self-hosted to external.
	fields["disable_fallbacks"] = true
	fields["metadata"] = map[string]string{"aethergate_request_id": call.RequestID}
	if call.Stream {
		fields["stream_options"] = map[string]bool{"include_usage": true}
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return nil, &CallError{Code: "encode_failed"}
	}
	target := *e.client.baseURL
	target.Path += "/v1/chat/completions"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, &CallError{Code: "request_invalid"}
	}
	request.Header.Set("Authorization", "Bearer "+e.key)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Request-ID", call.RequestID)
	response, err := e.http.Do(request)
	if err != nil {
		return nil, transportError(err)
	}
	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		return nil, &CallError{Status: response.StatusCode, Code: "upstream_status"}
	}
	return response, nil
}

// Complete performs a non-streaming call. Usage is nil when it was missing or
// inconsistent.
func (e *Engine) Complete(ctx context.Context, call Call) (json.RawMessage, *Usage, error) {
	call.Stream = false
	response, err := e.send(ctx, call)
	if err != nil {
		return nil, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxReplyBytes+1))
	if err != nil {
		return nil, nil, transportError(err)
	}
	var parsed envelope
	if len(body) > maxReplyBytes || json.Unmarshal(body, &parsed) != nil || len(parsed.Error) > 0 && string(parsed.Error) != "null" {
		return nil, nil, &CallError{Status: http.StatusBadGateway, Code: "invalid_reply"}
	}
	return body, parsed.Usage.normalize(), nil
}

// Stream starts a streaming call. The caller must Close it.
func (e *Engine) Stream(ctx context.Context, call Call) (*Stream, error) {
	call.Stream = true
	response, err := e.send(ctx, call)
	if err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 0, 64<<10), maxEventBytes)
	return &Stream{body: response.Body, scanner: scanner}, nil
}

// Event is one chunk of a stream.
type Event struct {
	Data      json.RawMessage
	Usage     *Usage
	UsageOnly bool // carries no choices, only the final usage
}

type Stream struct {
	body    io.ReadCloser
	scanner *bufio.Scanner
}

func (s *Stream) Close() error { return s.body.Close() }

// Next returns io.EOF only after the engine's explicit end marker. A connection
// that merely stops is io.ErrUnexpectedEOF, and an error reported by the engine
// is a *CallError with a status.
func (s *Stream) Next() (Event, error) {
	for s.scanner.Scan() {
		data, ok := bytes.CutPrefix(s.scanner.Bytes(), []byte("data:"))
		if !ok {
			continue // comments, event names and blank separators
		}
		data = bytes.TrimSpace(data)
		if len(data) == 0 {
			continue
		}
		if string(data) == "[DONE]" {
			return Event{}, io.EOF
		}
		var parsed envelope
		if json.Unmarshal(data, &parsed) != nil {
			return Event{}, io.ErrUnexpectedEOF
		}
		if len(parsed.Error) > 0 && string(parsed.Error) != "null" {
			return Event{}, &CallError{Status: http.StatusBadGateway, Code: "stream_error"}
		}
		usage := parsed.Usage.normalize()
		event := Event{Data: bytes.Clone(data), Usage: usage}
		if parsed.Usage != nil && !hasContent(parsed.Choices) {
			// OpenAI sends the final usage with no choices. LiteLLM adds an empty
			// one, which some clients would read as another piece of the answer.
			event.UsageOnly = true
			event.Data = withoutChoices(event.Data)
		}
		return event, nil
	}
	if err := s.scanner.Err(); err != nil {
		return Event{}, errors.Join(io.ErrUnexpectedEOF, err)
	}
	return Event{}, io.ErrUnexpectedEOF
}

func hasContent(choices []json.RawMessage) bool {
	for _, raw := range choices {
		var choice struct {
			Delta        map[string]json.RawMessage `json:"delta"`
			FinishReason *string                    `json:"finish_reason"`
		}
		if json.Unmarshal(raw, &choice) != nil || choice.FinishReason != nil {
			return true
		}
		for _, value := range choice.Delta {
			if string(value) != "null" {
				return true
			}
		}
	}
	return false
}

func withoutChoices(data json.RawMessage) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return data
	}
	fields["choices"] = json.RawMessage("[]")
	encoded, err := json.Marshal(fields)
	if err != nil {
		return data
	}
	return encoded
}

type envelope struct {
	Choices []json.RawMessage `json:"choices"`
	Error   json.RawMessage   `json:"error"`
	Usage   *wireUsage        `json:"usage"`
}

type wireUsage struct {
	Prompt        *int64 `json:"prompt_tokens"`
	Completion    *int64 `json:"completion_tokens"`
	Total         int64  `json:"total_tokens"`
	PromptDetails *struct {
		Cached int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionDetails *struct {
		Reasoning int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// normalize converts to one convention (cached is part of input, reasoning is
// part of output) and returns nil if the numbers cannot be trusted for billing.
func (w *wireUsage) normalize() *Usage {
	if w == nil || w.Prompt == nil || w.Completion == nil {
		return nil
	}
	usage := Usage{Input: *w.Prompt, Output: *w.Completion}
	if w.PromptDetails != nil {
		usage.CachedInput = w.PromptDetails.Cached
	}
	if w.CompletionDetails != nil {
		usage.Reasoning = w.CompletionDetails.Reasoning
	}
	if w.Total != 0 && w.Total != usage.Input+usage.Output {
		// Some services report reasoning tokens outside completion_tokens.
		if usage.Reasoning <= 0 || w.Total != usage.Input+usage.Output+usage.Reasoning {
			return nil
		}
		usage.Output += usage.Reasoning
	}
	if usage.Input <= 0 || usage.Output < 0 || usage.CachedInput < 0 || usage.CachedInput > usage.Input || usage.Reasoning < 0 {
		return nil
	}
	usage.Reasoning = min(usage.Reasoning, usage.Output)
	return &usage
}

func transportError(err error) error {
	var networkError net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &networkError) && networkError.Timeout() {
		return &CallError{Status: http.StatusGatewayTimeout, Code: "timeout"}
	}
	return &CallError{Code: "unreachable"}
}
