package modeldock

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// This file is the only place that talks to ModelDock itself. It expects the
// OpenAI format: GET /models and POST /chat/completions below the base URL.

const checkTimeout = 8 * time.Second

// Problem says why ModelDock cannot be used. It is safe to show and to log: it
// never contains the key or another system's words.
type Problem string

const (
	Timeout        Problem = "timeout"
	Unreachable    Problem = "unreachable"
	BadCertificate Problem = "certificate"
	Redirected     Problem = "redirected"
	KeyRefused     Problem = "key_refused"
	NoModelList    Problem = "no_model_list"
	Unavailable    Problem = "unavailable"
	VaultMissing   Problem = "vault_key_missing"
	KeyUnreadable  Problem = "key_unreadable"
	LiteLLMMissing Problem = "litellm_not_configured"
	LiteLLMFailed  Problem = "litellm_unavailable"
)

var explanations = map[Problem]string{
	Timeout:        "ModelDock did not answer in time.",
	Unreachable:    "ModelDock could not be reached. Check the address, and whether this server may connect to it.",
	BadCertificate: "This server does not trust ModelDock's HTTPS certificate.",
	Redirected:     "The address redirects somewhere else. Enter the final address.",
	KeyRefused:     "ModelDock refused the key.",
	NoModelList:    "The address answers, but not with a list of models. It usually ends in /v1.",
	Unavailable:    "ModelDock answered with an error. Try again in a moment.",
	VaultMissing:   "The key cannot be stored yet: set AETHERGATE_VAULT_KEK for the API and restart it.",
	KeyUnreadable:  "The saved key can no longer be decrypted, usually because AETHERGATE_VAULT_KEK changed. Enter the key again.",
	LiteLLMMissing: "The API does not know LiteLLM yet: set LITELLM_BASE_URL and LITELLM_MASTER_KEY.",
	LiteLLMFailed:  "LiteLLM, which forwards the requests, does not answer or refused the settings. Check that it is running.",
}

func (p Problem) Error() string { return explanations[p] }

// Offer is a model that ModelDock lists for our key.
type Offer struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
}

// normalizeAddress accepts what people copy: with or without the /v1, or the
// full address of one endpoint.
func normalizeAddress(address string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(address))
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return "", InputError("Enter the full address, such as https://modeldock.example.com/v1.")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", InputError("The address must not contain a user name, a password, a query or a fragment.")
	}
	path := strings.TrimRight(parsed.Path, "/")
	path = strings.TrimSuffix(strings.TrimSuffix(path, "/chat/completions"), "/models")
	if path == "" {
		path = "/v1"
	}
	return (&url.URL{Scheme: parsed.Scheme, Host: parsed.Host, Path: path}).String(), nil
}

// A redirect could carry the key to another host, so none is followed.
var noRedirects = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func send(ctx context.Context, method, target, key string, body io.Reader) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "AetherGate/1.0")
	return noRedirects.Do(request)
}

// ask checks the address and the key by listing ModelDock's models.
func ask(ctx context.Context, baseURL, key string) ([]Offer, Check) {
	started := time.Now()
	offers, problem := list(ctx, baseURL, key)
	return offers, Check{OK: problem == "", Problem: problem, Message: problem.Error(), ModelCount: len(offers),
		LatencyMS: time.Since(started).Milliseconds(), CheckedAt: started}
}

func list(ctx context.Context, baseURL, key string) ([]Offer, Problem) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	response, err := send(ctx, http.MethodGet, baseURL+"/models", key, nil)
	if err != nil {
		return nil, classify(err)
	}
	defer response.Body.Close()
	switch status := response.StatusCode; {
	case status == http.StatusOK:
	case status >= 300 && status < 400:
		return nil, Redirected
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return nil, KeyRefused
	case status == http.StatusTooManyRequests, status >= 500:
		return nil, Unavailable
	default:
		return nil, NoModelList
	}
	var answer struct {
		Data []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&answer); err != nil {
		if ctx.Err() != nil {
			return nil, Timeout
		}
		return nil, NoModelList
	}
	if answer.Data == nil {
		return nil, NoModelList
	}
	offers := make([]Offer, 0, len(answer.Data))
	for _, item := range answer.Data {
		if item.ID != "" {
			offers = append(offers, Offer{Name: item.ID, Provider: item.OwnedBy})
		}
	}
	slices.SortFunc(offers, func(a, b Offer) int { return strings.Compare(a.Name, b.Name) })
	return slices.CompactFunc(offers, func(a, b Offer) bool { return a.Name == b.Name }), ""
}

func classify(err error) Problem {
	var certificate *tls.CertificateVerificationError
	var timeout net.Error
	switch {
	case errors.As(err, &certificate):
		return BadCertificate
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return Timeout
	default:
		return Unreachable
	}
}

// streamsUsage finds out whether a streamed answer carries token counts. failure
// explains why there was no such answer.
func streamsUsage(ctx context.Context, baseURL, key, model string, fields map[string]json.RawMessage) (reported bool, failure string) {
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	body := map[string]any{"model": model, "stream": true, "stream_options": map[string]bool{"include_usage": true}}
	for name, value := range fields {
		body[name] = value
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return false, "The request could not be built."
	}
	response, err := send(ctx, http.MethodPost, baseURL+"/chat/completions", key, bytes.NewReader(encoded))
	if err != nil {
		return false, classify(err).Error()
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false, explain(response.StatusCode)
	}
	finished := false
	scanner := bufio.NewScanner(io.LimitReader(response.Body, 8<<20))
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		data, found := bytes.CutPrefix(scanner.Bytes(), []byte("data:"))
		var chunk struct {
			Usage *struct {
				Prompt     int64  `json:"prompt_tokens"`
				Completion *int64 `json:"completion_tokens"`
			} `json:"usage"`
		}
		if found && json.Unmarshal(data, &chunk) == nil && chunk.Usage != nil && chunk.Usage.Prompt > 0 && chunk.Usage.Completion != nil {
			reported = true
		}
		finished = finished || found && string(bytes.TrimSpace(data)) == "[DONE]"
	}
	if !finished {
		return false, "The stream ended early or never started."
	}
	return reported, ""
}

// explain turns the status of a failed model request into advice.
func explain(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return "ModelDock rejected the request. Check the model's output limit."
	case http.StatusUnauthorized, http.StatusForbidden:
		return "ModelDock's key may not use this model."
	case http.StatusPaymentRequired:
		return "ModelDock's account has no credit left."
	case http.StatusNotFound:
		return "ModelDock does not know this model."
	case http.StatusTooManyRequests:
		return "ModelDock is busy, or its quota is used up."
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "No answer arrived in time."
	default:
		return fmt.Sprintf("ModelDock answered with error %d.", status)
	}
}
