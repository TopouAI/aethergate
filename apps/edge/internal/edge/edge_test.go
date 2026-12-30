package edge_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/topoai/aethergate/apps/edge/internal/edge"
	"github.com/topoai/aethergate/internal/ledger"
	"github.com/topoai/aethergate/internal/litellm"
	"github.com/topoai/aethergate/tools/mockllm/mock"
)

const (
	secret  = "ag_live_test"
	modelID = "self-hosted-model"
	balance = 10_000_000
)

type harness struct {
	url    string
	store  *ledger.Memory
	logs   *logBuffer
	engine string // where the engine is
	stats  string // where the inference service reports what it really did
}

type logBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *logBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(data)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

// newHarness talks straight to the mock inference service by default. With
// AETHERGATE_TEST_LITELLM_URL, _KEY and AETHERGATE_TEST_MOCK_URL set, the same
// tests run through a real LiteLLM. They are the gate for every LiteLLM upgrade.
func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{store: ledger.NewMemory(), logs: &logBuffer{}, engine: os.Getenv("AETHERGATE_TEST_LITELLM_URL"), stats: os.Getenv("AETHERGATE_TEST_MOCK_URL")}
	key := os.Getenv("AETHERGATE_TEST_LITELLM_KEY")
	if h.engine == "" {
		upstream := httptest.NewServer(mock.Handler())
		t.Cleanup(upstream.Close)
		h.engine, h.stats, key = upstream.URL, upstream.URL, "test"
	}
	engine, err := litellm.NewEngine(h.engine, key)
	if err != nil {
		t.Fatal(err)
	}
	h.store.AddModel(ledger.Model{ID: modelID, Provider: "self-hosted", ContextWindow: 100_000, MaxOutputTokens: 1_000})
	h.store.AddCaller(sha256.Sum256([]byte(secret)), ledger.Caller{APIKeyID: "key", OrganizationID: "org", RPM: 1000, TPM: 1_000_000, Models: []string{modelID, soldAs, "modeldock/" + dockName}})
	h.price(t)
	h.topup(t, balance)
	config := edge.DefaultConfig()
	config.DrainTimeout = 5 * time.Second
	server := httptest.NewServer(edge.New(slog.New(slog.NewJSONHandler(h.logs, nil)), h.store, engine, config).Handler())
	t.Cleanup(server.Close)
	h.url = server.URL
	return h
}

func (h *harness) price(t *testing.T) {
	t.Helper()
	if _, err := h.store.SetPrice(t.Context(), ledger.Price{ModelID: modelID, InputMicrosPerMillion: 2_000_000, CachedInputMicrosPerMillion: 1_000_000, OutputMicrosPerMillion: 8_000_000, CreatedBy: "t"}); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) topup(t *testing.T, micros int64) {
	t.Helper()
	if _, err := h.store.Post(t.Context(), ledger.PostInput{OrganizationID: "org", Kind: ledger.KindTopup, AmountMicros: micros, IdempotencyKey: ledger.NewID(""), CreatedBy: "t"}); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) call(t *testing.T, ctx context.Context, content, extra string) *http.Response {
	t.Helper()
	body := `{"model":"` + modelID + `","messages":[{"role":"user","content":"` + content + `"}]` + extra + `}`
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, h.url+"/v1/chat/completions", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+secret)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { response.Body.Close() })
	return response
}

func read(t *testing.T, response *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func (h *harness) mockTotals(t *testing.T) (requests, input, output int64) {
	t.Helper()
	response, err := http.Get(h.stats + "/stats")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var totals struct{ Requests, Input, Output int64 }
	if err := json.NewDecoder(response.Body).Decode(&totals); err != nil {
		t.Fatal(err)
	}
	return totals.Requests, totals.Input, totals.Output
}

// finished waits for the only request to close and checks the money adds up.
func (h *harness) finished(t *testing.T, status string) ledger.Request {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		requests, _ := h.store.Requests(t.Context(), "org", "", 10)
		if len(requests) != 1 {
			t.Fatalf("expected one request, got %d", len(requests))
		}
		if requests[0].Status != ledger.StatusReserved {
			if requests[0].Status != status {
				t.Fatalf("status %s (%s), want %s", requests[0].Status, requests[0].Reason, status)
			}
			held := int64(0)
			if status == ledger.StatusNeedsReview {
				held = requests[0].HoldMicros
			}
			accounts, _ := h.store.Accounts(t.Context())
			if accounts[0].HeldMicros != held || accounts[0].BalanceMicros != balance-requests[0].ChargeMicros {
				t.Fatalf("account %+v does not match request %+v", accounts[0], requests[0])
			}
			return requests[0]
		}
		if time.Now().After(deadline) {
			t.Fatal("the request never finished")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestChargesExactlyWhatTheInferenceServiceReports(t *testing.T) {
	for name, extra := range map[string]string{"plain": ``, "stream": `,"stream":true`} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			_, inputBefore, outputBefore := h.mockTotals(t)
			response := h.call(t, t.Context(), "hello [cached] [tokens=20]", extra)
			body := read(t, response)
			if response.StatusCode != http.StatusOK || !strings.Contains(body, "你好") || response.Header.Get("X-Request-ID") == "" {
				t.Fatalf("%d %s", response.StatusCode, body)
			}
			_, input, output := h.mockTotals(t)
			input, output = input-inputBefore, output-outputBefore
			got := h.finished(t, ledger.StatusSettled)
			cached := input / 2
			if got.InputTokens != input || got.OutputTokens != output || output != 20 || got.CachedInputTokens != cached {
				t.Fatalf("billed %+v, the service counted %d in (%d cached) and %d out", got.Usage, input, cached, output)
			}
			if want := (input-cached)*2 + cached + output*8; got.ChargeMicros != want {
				t.Fatalf("charged %d, want %d", got.ChargeMicros, want)
			}
			for header := range response.Header {
				if strings.Contains(strings.ToLower(header), "litellm") {
					t.Errorf("internal header %s reached the customer", header)
				}
			}
		})
	}
}

func TestStreamFormat(t *testing.T) {
	for name, test := range map[string]struct {
		extra string
		usage bool
	}{
		"usage hidden by default": {`,"stream":true`, false},
		"usage on request":        {`,"stream":true,"stream_options":{"include_usage":true}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			body := read(t, newHarness(t).call(t, t.Context(), "hi", test.extra))
			scanner := bufio.NewScanner(strings.NewReader(body))
			usage, done := false, false
			for scanner.Scan() {
				data, ok := strings.CutPrefix(scanner.Text(), "data: ")
				if !ok {
					continue
				}
				if data == "[DONE]" {
					done = true
					continue
				}
				var chunk struct {
					Model   string
					Choices []any
					Usage   any
				}
				if err := json.Unmarshal([]byte(data), &chunk); err != nil || chunk.Model != modelID {
					t.Fatalf("bad chunk %s", data)
				}
				if len(chunk.Choices) == 0 {
					if !test.usage {
						t.Fatalf("unexpected chunk without choices: %s", data)
					}
					usage = usage || chunk.Usage != nil
				}
			}
			if !done || usage != test.usage {
				t.Fatalf("done %v, usage %v:\n%s", done, usage, body)
			}
		})
	}
}

func TestFailuresAreNotCharged(t *testing.T) {
	for name, extra := range map[string]string{"plain": ``, "stream": `,"stream":true`} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			response := h.call(t, t.Context(), "[fail]", extra)
			body := read(t, response)
			if response.StatusCode < 500 || !strings.Contains(body, "upstream_error") {
				t.Fatalf("%d %s", response.StatusCode, body)
			}
			if strings.Contains(body, "mock") || strings.Contains(body, h.engine) {
				t.Fatalf("internal details reached the customer: %s", body)
			}
			h.finished(t, ledger.StatusReleased)
		})
	}
	t.Run("busy", func(t *testing.T) {
		h := newHarness(t)
		if response := h.call(t, t.Context(), "[busy]", ``); response.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("status %d", response.StatusCode)
		}
		h.finished(t, ledger.StatusReleased)
	})
}

func TestInterruptedStreamIsNeverFinishedSilently(t *testing.T) {
	h := newHarness(t)
	body := read(t, h.call(t, t.Context(), "[cut] [tokens=20]", `,"stream":true`))
	if strings.Contains(body, "[DONE]") || !strings.Contains(body, "upstream_error") {
		t.Fatalf("the customer was not told about the interruption:\n%s", body)
	}
	requests, _ := h.store.Requests(t.Context(), "org", "", 1)
	// LiteLLM reports an explicit error, a direct connection just ends.
	if status := requests[0].Status; status != ledger.StatusReleased && status != ledger.StatusNeedsReview {
		t.Fatalf("status %s", status)
	}
}

func TestCustomerDisconnectStillSettles(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancel(t.Context())
	response := h.call(t, ctx, "[slow] [tokens=10]", `,"stream":true`)
	if _, err := bufio.NewReader(response.Body).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	cancel()
	if got := h.finished(t, ledger.StatusSettled); got.OutputTokens != 10 {
		t.Fatalf("billed %+v", got.Usage)
	}
}

func TestRefusedBeforeReachingTheModel(t *testing.T) {
	h := newHarness(t)
	before, _, _ := h.mockTotals(t)
	valid := `"messages":[{"role":"user","content":"x"}]`
	for name, test := range map[string]struct {
		key, body string
		status    int
	}{
		"no key":           {"", `{}`, 401},
		"wrong key":        {"ag_live_wrong", `{}`, 401},
		"other model":      {secret, `{"model":"gpt-5-mini",` + valid + `}`, 404},
		"redirect":         {secret, `{"model":"` + modelID + `","api_base":"http://evil.test",` + valid + `}`, 400},
		"fallbacks":        {secret, `{"model":"` + modelID + `","fallbacks":["x"],` + valid + `}`, 400},
		"mock response":    {secret, `{"model":"` + modelID + `","mock_response":"free",` + valid + `}`, 400},
		"too many tokens":  {secret, `{"model":"` + modelID + `","max_tokens":1001,` + valid + `}`, 400},
		"image":            {secret, `{"model":"` + modelID + `","messages":[{"role":"user","content":[{"type":"image_url"}]}]}`, 400},
		"no messages":      {secret, `{"model":"` + modelID + `"}`, 400},
		"two token limits": {secret, `{"model":"` + modelID + `","max_tokens":1,"max_completion_tokens":2,` + valid + `}`, 400},
		"not json":         {secret, `[`, 400},
	} {
		t.Run(name, func(t *testing.T) {
			request, _ := http.NewRequest(http.MethodPost, h.url+"/v1/chat/completions", strings.NewReader(test.body))
			request.Header.Set("Authorization", "Bearer "+test.key)
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != test.status {
				t.Fatalf("status %d, want %d", response.StatusCode, test.status)
			}
		})
	}
	h.price(t)
	t.Run("not enough balance", func(t *testing.T) {
		if _, err := h.store.Post(t.Context(), ledger.PostInput{OrganizationID: "org", Kind: ledger.KindAdjustment, AmountMicros: 100 - balance, IdempotencyKey: "drain", CreatedBy: "t"}); err != nil {
			t.Fatal(err)
		}
		if response := h.call(t, t.Context(), "hi", ``); response.StatusCode != http.StatusPaymentRequired {
			t.Fatalf("status %d", response.StatusCode)
		}
	})
	if after, _, _ := h.mockTotals(t); after != before {
		t.Fatalf("%d refused requests reached the model", after-before)
	}
}

func TestMissingUsageIsNeverSettledAsZero(t *testing.T) {
	if os.Getenv("AETHERGATE_TEST_LITELLM_URL") != "" {
		t.Skip("LiteLLM fills in its own estimate; see docs/architecture/edge.md")
	}
	for name, extra := range map[string]string{"plain": ``, "stream": `,"stream":true`} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			read(t, h.call(t, t.Context(), "[nousage]", extra))
			h.finished(t, ledger.StatusNeedsReview)
		})
	}
}

func TestLogsContainNoCustomerContent(t *testing.T) {
	h := newHarness(t)
	read(t, h.call(t, t.Context(), "private-words", `,"stream":true`))
	h.finished(t, ledger.StatusSettled)
	time.Sleep(50 * time.Millisecond)
	if logs := h.logs.String(); strings.Contains(logs, "private-words") || strings.Contains(logs, "你好") || strings.Contains(logs, secret) {
		t.Fatalf("customer content was logged: %s", logs)
	}
}
