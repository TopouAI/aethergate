// Package smoke drives a running stack the way an operator and a customer
// would: API, edge, PostgreSQL, LiteLLM and a model service. It is skipped
// unless AETHERGATE_SMOKE_API_URL is set. Use it only against a test database,
// because ledger history cannot be deleted.
package smoke

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/topoai/aethergate/internal/ledger"
	"github.com/topoai/aethergate/tools/mockllm/mock"
)

const modelID = "self-hosted-model"

var client = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 64}}

func send(t *testing.T, method, url, token string, body any) (int, []byte) {
	t.Helper()
	encoded, _ := json.Marshal(body)
	request, err := http.NewRequest(method, url, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-AetherGate-Actor", "smoke-test")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, data
}

// operate calls the API as the operator and requires success.
func operate(t *testing.T, method, path string, body, into any) {
	t.Helper()
	status, data := send(t, method, os.Getenv("AETHERGATE_SMOKE_API_URL")+"/api/v1/"+path, os.Getenv("AETHERGATE_ADMIN_TOKEN"), body)
	if status >= 300 {
		t.Fatalf("%s %s: %d %s", method, path, status, data)
	}
	if into != nil {
		if err := json.Unmarshal(data, into); err != nil {
			t.Fatal(err)
		}
	}
}

func post(t *testing.T, path string, body, into any) {
	t.Helper()
	operate(t, http.MethodPost, path, body, into)
}

// customer creates a customer whose key may use these models.
func customer(t *testing.T, models ...string) (organizationID, key string) {
	t.Helper()
	suffix := strings.ToLower(ledger.NewID(""))[:8]
	var organization struct{ Data struct{ ID string } }
	post(t, "organizations", map[string]string{"name": "Smoke " + suffix, "slug": "smoke-" + suffix, "plan": "Evaluation", "region": "cn-east", "owner": "smoke@example.test"}, &organization)
	var created struct{ Secret string }
	post(t, "api-keys", map[string]any{"organizationId": organization.Data.ID, "name": "smoke", "project": "Smoke", "models": models, "rpm": 5000, "tpm": 10000000, "createdBy": "smoke@example.test"}, &created)
	return organization.Data.ID, created.Secret
}

func topUp(t *testing.T, organizationID string, amount int64) {
	t.Helper()
	post(t, "billing/entries", map[string]any{"organizationId": organizationID, "kind": "topup", "amountMicros": amount, "idempotencyKey": "smoke-topup"}, nil)
}

func setPrice(t *testing.T, model string) {
	t.Helper()
	post(t, "billing/prices", map[string]any{"modelId": model, "inputMicrosPerMillion": 2_000_000, "cachedInputMicrosPerMillion": 500_000, "outputMicrosPerMillion": 8_000_000}, nil)
}

func sellOwnModel(t *testing.T) {
	t.Helper()
	post(t, "models", map[string]any{"id": modelID, "provider": "self-hosted", "displayName": "Self-hosted model", "status": "active", "contextWindow": 128000, "maxOutputTokens": 8192, "regions": []string{"cn"}}, nil)
	setPrice(t, modelID)
}

func ask(t *testing.T, key, model, content string, stream bool) (int, []byte) {
	t.Helper()
	return send(t, http.MethodPost, os.Getenv("AETHERGATE_SMOKE_EDGE_URL")+"/v1/chat/completions", key, map[string]any{"model": model, "stream": stream, "max_tokens": 200,
		"messages": []map[string]string{{"role": "user", "content": content}}})
}

func TestStack(t *testing.T) {
	if os.Getenv("AETHERGATE_SMOKE_API_URL") == "" {
		t.Skip("AETHERGATE_SMOKE_API_URL is not set")
	}
	sellOwnModel(t)
	organizationID, key := customer(t, modelID)
	chat := func(content string, stream bool) (int, []byte) {
		return ask(t, key, modelID, content, stream)
	}
	if status, body := chat("before any top-up", false); status != http.StatusPaymentRequired {
		t.Fatalf("a customer without balance got %d %s", status, body)
	}
	const topup = 100_000_000
	topUp(t, organizationID, topup)
	if status, body := chat("hello [cached]", false); status != 200 || !bytes.Contains(body, []byte("choices")) {
		t.Fatalf("plain call: %d %s", status, body)
	}
	if status, body := chat("hello [tokens=40]", true); status != 200 || !bytes.HasSuffix(bytes.TrimSpace(body), []byte("[DONE]")) {
		t.Fatalf("stream: %d %s", status, body)
	}
	if status, body := chat("[fail]", false); status < 500 {
		t.Fatalf("failing model: %d %s", status, body)
	}

	// One customer, 16 parallel callers: the worst case for the account lock.
	const callers, each = 16, 20
	latencies := make([]time.Duration, callers*each)
	var wait sync.WaitGroup
	started := time.Now()
	for caller := range callers {
		wait.Go(func() {
			for index := range each {
				begin := time.Now()
				if status, body := chat("load", true); status != 200 {
					t.Errorf("load: %d %s", status, body)
				}
				latencies[caller*each+index] = time.Since(begin)
			}
		})
	}
	wait.Wait()
	slices.Sort(latencies)
	t.Logf("%d streamed calls, %d at a time: %.0f/s, p50 %s, p95 %s", len(latencies), callers,
		float64(len(latencies))/time.Since(started).Seconds(), latencies[len(latencies)/2], latencies[len(latencies)*95/100])

	var accounts struct{ Data []ledger.Account }
	var requests struct{ Data []ledger.Request }
	var entries struct{ Data []ledger.Entry }
	get := func(path string, into any) {
		t.Helper()
		operate(t, http.MethodGet, "billing/"+path, nil, into)
	}
	// The answer reaches the customer just before settlement commits.
	deadline := time.Now().Add(10 * time.Second)
	for {
		get(fmt.Sprintf("requests?organizationId=%s&status=reserved", organizationID), &requests)
		if len(requests.Data) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d requests never settled", len(requests.Data))
		}
		time.Sleep(50 * time.Millisecond)
	}
	get("accounts", &accounts)
	get("requests?limit=500&organizationId="+organizationID, &requests)
	get("entries?limit=500&organizationId="+organizationID, &entries)
	var charged, posted int64
	byStatus := map[string]int{}
	for _, request := range requests.Data {
		charged += request.ChargeMicros
		byStatus[request.Status]++
	}
	for _, entry := range entries.Data {
		posted += entry.AmountMicros
	}
	if byStatus[ledger.StatusSettled] != callers*each+2 || byStatus[ledger.StatusReleased] != 1 {
		t.Fatalf("unexpected outcomes %v", byStatus)
	}
	for _, account := range accounts.Data {
		if account.OrganizationID == organizationID {
			if account.HeldMicros != 0 || account.BalanceMicros != topup-charged || account.BalanceMicros != posted {
				t.Fatalf("account %+v, charged %d, entries sum %d", account, charged, posted)
			}
			return
		}
	}
	t.Fatal("the account is missing")
}

// TestModelDock replaces the stack's ModelDock connection with the pretend one
// in tools/mockllm, at the address where LiteLLM and the API can reach it.
func TestModelDock(t *testing.T) {
	address := os.Getenv("AETHERGATE_SMOKE_MODELDOCK_URL")
	if address == "" {
		t.Skip("AETHERGATE_SMOKE_MODELDOCK_URL is not set")
	}
	var saved json.RawMessage
	operate(t, http.MethodPut, "modeldock", map[string]string{"baseUrl": address, "key": mock.ModelDockKey}, &saved)
	if bytes.Contains(saved, []byte(mock.ModelDockKey)) {
		t.Fatalf("the answer shows the key: %s", saved)
	}
	model := "smoke-" + strings.ToLower(ledger.NewID(""))[:8]
	operate(t, http.MethodPut, "modeldock/models", map[string]any{"id": model, "name": "vendor/mock-large", "provider": "Vendor", "contextWindow": 128000, "maxOutputTokens": 8192}, nil)
	setPrice(t, model)
	sellOwnModel(t)
	var tested struct {
		Data struct{ OK, ReportsUsage bool }
	}
	post(t, "modeldock/models/test", map[string]string{"id": model}, &tested)
	if !tested.Data.OK || !tested.Data.ReportsUsage {
		t.Fatalf("model test: %+v", tested.Data)
	}

	organizationID, key := customer(t, model, modelID)
	topUp(t, organizationID, 10_000_000)
	expect := func(name string, status int) {
		t.Helper()
		for _, stream := range []bool{false, true} {
			if got, body := ask(t, key, name, "hello [tokens=20]", stream); got != status || bytes.Contains(body, []byte("vendor/mock-large")) {
				t.Fatalf("%s, stream %v: %d %s", name, stream, got, body)
			}
		}
	}
	expect(model, http.StatusOK)
	post(t, "modeldock/disable", nil, nil)
	expect(model, http.StatusServiceUnavailable)
	expect(modelID, http.StatusOK)
	post(t, "modeldock/enable", nil, nil)
	expect(model, http.StatusOK)
	post(t, "modeldock/models/remove", map[string]string{"id": model}, nil)
	expect(model, http.StatusNotFound)
}
