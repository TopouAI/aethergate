package edge_test

import (
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/topoai/aethergate/internal/ledger"
	"github.com/topoai/aethergate/internal/litellm"
	"github.com/topoai/aethergate/tools/mockllm/mock"
)

const (
	soldAs   = "public-name"
	dockName = "vendor/mock-large"
)

// connect sells a ModelDock model besides the self-hosted one. With a real
// LiteLLM it also needs AETHERGATE_TEST_LITELLM_MASTER_KEY and, as LiteLLM sees
// it, AETHERGATE_TEST_MODELDOCK_URL.
func (h *harness) connect(t *testing.T, name string) {
	t.Helper()
	address, key := h.stats+"/modeldock/v1", "test"
	if os.Getenv("AETHERGATE_TEST_LITELLM_URL") != "" {
		address, key = os.Getenv("AETHERGATE_TEST_MODELDOCK_URL"), os.Getenv("AETHERGATE_TEST_LITELLM_MASTER_KEY")
		if address == "" {
			t.Skip("AETHERGATE_TEST_MODELDOCK_URL is not set")
		}
	}
	client, err := litellm.New(h.engine, key, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetModelDock(t.Context(), address, mock.ModelDockKey); err != nil {
		t.Fatal(err)
	}
	h.sell(t, ledger.Model{ID: soldAs, Provider: "Vendor", ContextWindow: 100_000, MaxOutputTokens: 1_000, ModelDock: name})
}

func (h *harness) sell(t *testing.T, model ledger.Model) {
	t.Helper()
	h.store.AddModel(model)
	if _, err := h.store.SetPrice(t.Context(), ledger.Price{ModelID: model.ID, InputMicrosPerMillion: 2_000_000, CachedInputMicrosPerMillion: 1_000_000, OutputMicrosPerMillion: 8_000_000, CreatedBy: "t"}); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) request(t *testing.T, method, path, body string) *http.Response {
	t.Helper()
	request, _ := http.NewRequestWithContext(t.Context(), method, h.url+path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+secret)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { response.Body.Close() })
	return response
}

func (h *harness) ask(t *testing.T, content, extra string) (int, string) {
	t.Helper()
	response := h.request(t, http.MethodPost, "/v1/chat/completions", `{"model":"`+soldAs+`","messages":[{"role":"user","content":"`+content+`"}]`+extra+`}`)
	return response.StatusCode, read(t, response)
}

// fromMock reads what the inference services themselves saw.
func (h *harness) fromMock(t *testing.T, path string, into any) {
	t.Helper()
	response, err := http.Get(h.stats + path)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if err := json.NewDecoder(response.Body).Decode(into); err != nil {
		t.Fatal(err)
	}
}

type mockCounts struct{ Requests, Input, Output int64 }

func (h *harness) dockCounts(t *testing.T) (counts mockCounts) {
	t.Helper()
	h.fromMock(t, "/modeldock/stats", &counts)
	return counts
}

func TestModelDockAnswersAndIsChargedExactly(t *testing.T) {
	for name, extra := range map[string]string{"plain": ``, "stream": `,"stream":true`} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.connect(t, dockName)
			ownBefore, _, _ := h.mockTotals(t)
			before := h.dockCounts(t)
			status, body := h.ask(t, "hello [cached] [tokens=20]", extra)
			if status != http.StatusOK || !strings.Contains(body, "你好") || !strings.Contains(body, soldAs) || strings.Contains(body, dockName) {
				t.Fatalf("%d %s", status, body)
			}
			got, after := h.finished(t, ledger.StatusSettled), h.dockCounts(t)
			input, output := after.Input-before.Input, after.Output-before.Output
			if after.Requests-before.Requests != 1 || got.InputTokens != input || got.OutputTokens != output || output != 20 || got.CachedInputTokens != input/2 {
				t.Fatalf("billed %+v, ModelDock counted %+v before and %+v after", got.Usage, before, after)
			}
			if own, _, _ := h.mockTotals(t); own != ownBefore {
				t.Fatal("the request also reached our own engine")
			}
			if logs := h.logs.String(); strings.Contains(logs, mock.ModelDockKey) || !strings.Contains(logs, `"engine":"modeldock"`) {
				t.Fatalf("logs: %s", logs)
			}
		})
	}
}

// A field that LiteLLM drops or rewrites changes the answer without any error.
func TestModelDockReceivesEveryFieldUnchanged(t *testing.T) {
	h := newHarness(t)
	h.connect(t, dockName)
	fields := `"messages":[{"role":"system","content":"s"},{"role":"user","content":[{"type":"text","text":"hi"}]}],
		"temperature":0.3,"top_p":0.9,"top_k":5,"min_p":0.1,"seed":7,"stop":["x"],"presence_penalty":0.1,"frequency_penalty":0.2,
		"repetition_penalty":1.1,"logit_bias":{"1":1},"logprobs":true,"top_logprobs":2,"response_format":{"type":"json_schema","json_schema":
		{"name":"a","strict":true,"schema":{"type":"object","properties":{"a":{"type":"string"}},"required":["a"],"additionalProperties":false}}},
		"tools":[{"type":"function","function":{"name":"f","description":"d","strict":true,"parameters":{"type":"object","properties":
		{"q":{"type":"string"}},"required":["q"],"additionalProperties":false}}}],"tool_choice":"auto","parallel_tool_calls":false,
		"reasoning_effort":"low","thinking":{"type":"enabled","budget_tokens":1024},"chat_template_kwargs":{"enable_thinking":false},
		"max_tokens":50,"n":1`
	response := h.request(t, http.MethodPost, "/v1/chat/completions", `{"model":"`+soldAs+`",`+fields+`}`)
	if body := read(t, response); response.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", response.StatusCode, body)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(`{"model":"`+dockName+`",`+fields+`}`), &want); err != nil {
		t.Fatal(err)
	}
	var last struct {
		Key  string
		Body map[string]any
	}
	h.fromMock(t, "/modeldock/last", &last)
	if last.Key != mock.ModelDockKey {
		t.Errorf("ModelDock was called with the key %q", last.Key)
	}
	if last.Body["stream"] == false { // the same as leaving it out
		delete(last.Body, "stream")
	}
	for name := range want {
		if !reflect.DeepEqual(last.Body[name], want[name]) {
			t.Errorf("%s arrived as %v instead of %v", name, last.Body[name], want[name])
		}
		delete(last.Body, name)
	}
	if len(last.Body) > 0 {
		t.Errorf("fields that the customer did not send: %v", last.Body)
	}
}

func TestSelfHostedModelsNeverReachModelDock(t *testing.T) {
	h := newHarness(t)
	h.connect(t, dockName)
	// The name alone must not route a self-hosted model to ModelDock.
	sneaky := "modeldock/" + dockName
	h.sell(t, ledger.Model{ID: sneaky, Provider: "self-hosted", ContextWindow: 100_000, MaxOutputTokens: 1_000})
	before := h.dockCounts(t)
	if response := h.call(t, t.Context(), "hello", ``); response.StatusCode != http.StatusOK {
		t.Fatalf("status %d", response.StatusCode)
	}
	if response := h.call(t, t.Context(), "[fail]", ``); response.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d", response.StatusCode)
	}
	response := h.request(t, http.MethodPost, "/v1/chat/completions", `{"model":"`+sneaky+`","messages":[{"role":"user","content":"x"}]}`)
	if response.StatusCode != http.StatusBadGateway {
		t.Fatalf("a self-hosted model with ModelDock's prefix: %d %s", response.StatusCode, read(t, response))
	}
	if after := h.dockCounts(t); after != before {
		t.Fatalf("ModelDock received %d requests", after.Requests-before.Requests)
	}
}

func TestModelDockFailuresAreSentOnceAndNotCharged(t *testing.T) {
	for content, want := range map[string]int{"[fail]": http.StatusBadGateway, "[busy]": http.StatusTooManyRequests} {
		t.Run(content, func(t *testing.T) {
			h := newHarness(t)
			h.connect(t, dockName)
			before := h.dockCounts(t)
			status, body := h.ask(t, content, ``)
			if status != want || strings.Contains(body, "mock") || strings.Contains(strings.ToLower(body), "modeldock") {
				t.Fatalf("%d %s", status, body)
			}
			h.finished(t, ledger.StatusReleased)
			if after := h.dockCounts(t); after.Requests-before.Requests != 1 {
				t.Fatalf("ModelDock received %d requests", after.Requests-before.Requests)
			}
			// One failure must not take the model away from the next customer.
			if status, body := h.ask(t, "hello", ``); status != http.StatusOK {
				t.Fatalf("the next request: %d %s", status, body)
			}
		})
	}
	t.Run("unknown model", func(t *testing.T) {
		h := newHarness(t)
		h.connect(t, "vanished")
		if status, body := h.ask(t, "hello", ``); status != http.StatusBadGateway {
			t.Fatalf("%d %s", status, body)
		}
		h.finished(t, ledger.StatusReleased)
	})
}

func TestPausedModelDockHoldsNoMoney(t *testing.T) {
	h := newHarness(t)
	h.connect(t, dockName)
	listed := func() string { return read(t, h.request(t, http.MethodGet, "/v1/models", ``)) }
	if body := listed(); !strings.Contains(body, soldAs) || strings.Contains(body, dockName) {
		t.Fatalf("models: %s", body)
	}
	h.sell(t, ledger.Model{ID: soldAs, Provider: "Vendor", ContextWindow: 100_000, MaxOutputTokens: 1_000, ModelDock: dockName, Paused: true})
	before := h.dockCounts(t)
	status, body := h.ask(t, "hello", ``)
	if status != http.StatusServiceUnavailable || !strings.Contains(body, "model_unavailable") {
		t.Fatalf("%d %s", status, body)
	}
	if body := listed(); strings.Contains(body, soldAs) || !strings.Contains(body, modelID) {
		t.Fatalf("models while paused: %s", body)
	}
	if requests, _ := h.store.Requests(t.Context(), "org", "", 10); len(requests) != 0 || h.dockCounts(t) != before {
		t.Fatalf("the request was recorded or sent: %+v", requests)
	}
	if response := h.call(t, t.Context(), "hello", ``); response.StatusCode != http.StatusOK {
		t.Fatalf("the self-hosted model: %d", response.StatusCode)
	}
}
