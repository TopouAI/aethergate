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

func TestStack(t *testing.T) {
	api, edge := os.Getenv("AETHERGATE_SMOKE_API_URL"), os.Getenv("AETHERGATE_SMOKE_EDGE_URL")
	admin := os.Getenv("AETHERGATE_ADMIN_TOKEN")
	if api == "" {
		t.Skip("AETHERGATE_SMOKE_API_URL is not set")
	}
	post := func(path string, body, into any) {
		t.Helper()
		status, data := send(t, http.MethodPost, api+"/api/v1/"+path, admin, body)
		if status >= 300 {
			t.Fatalf("POST %s: %d %s", path, status, data)
		}
		if into != nil {
			if err := json.Unmarshal(data, into); err != nil {
				t.Fatal(err)
			}
		}
	}
	suffix := strings.ToLower(ledger.NewID(""))[:8]
	var organization struct{ Data struct{ ID string } }
	post("organizations", map[string]string{"name": "Smoke " + suffix, "slug": "smoke-" + suffix, "plan": "Evaluation", "region": "cn-east", "owner": "smoke@example.test"}, &organization)
	post("models", map[string]any{"id": modelID, "provider": "self-hosted", "displayName": "Self-hosted model", "status": "active", "contextWindow": 128000, "maxOutputTokens": 8192, "regions": []string{"cn"}}, nil)
	var key struct{ Secret string }
	post("api-keys", map[string]any{"organizationId": organization.Data.ID, "name": "smoke", "project": "Smoke", "models": []string{modelID}, "rpm": 5000, "tpm": 10000000, "createdBy": "smoke@example.test"}, &key)
	post("billing/prices", map[string]any{"modelId": modelID, "inputMicrosPerMillion": 2_000_000, "cachedInputMicrosPerMillion": 500_000, "outputMicrosPerMillion": 8_000_000}, nil)

	chat := func(content string, stream bool) (int, []byte) {
		return send(t, http.MethodPost, edge+"/v1/chat/completions", key.Secret, map[string]any{"model": modelID, "stream": stream, "max_tokens": 200,
			"messages": []map[string]string{{"role": "user", "content": content}}})
	}
	if status, body := chat("before any top-up", false); status != http.StatusPaymentRequired {
		t.Fatalf("a customer without balance got %d %s", status, body)
	}
	const topup = 100_000_000
	post("billing/entries", map[string]any{"organizationId": organization.Data.ID, "kind": "topup", "amountMicros": topup, "idempotencyKey": "smoke-topup"}, nil)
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
		status, data := send(t, http.MethodGet, api+"/api/v1/billing/"+path, admin, nil)
		if status != 200 || json.Unmarshal(data, into) != nil {
			t.Fatalf("GET %s: %d %s", path, status, data)
		}
	}
	// The answer reaches the customer just before settlement commits.
	deadline := time.Now().Add(10 * time.Second)
	for {
		get(fmt.Sprintf("requests?organizationId=%s&status=reserved", organization.Data.ID), &requests)
		if len(requests.Data) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d requests never settled", len(requests.Data))
		}
		time.Sleep(50 * time.Millisecond)
	}
	get("accounts", &accounts)
	get("requests?limit=500&organizationId="+organization.Data.ID, &requests)
	get("entries?limit=500&organizationId="+organization.Data.ID, &entries)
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
		if account.OrganizationID == organization.Data.ID {
			if account.HeldMicros != 0 || account.BalanceMicros != topup-charged || account.BalanceMicros != posted {
				t.Fatalf("account %+v, charged %d, entries sum %d", account, charged, posted)
			}
			return
		}
	}
	t.Fatal("the account is missing")
}
