package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/topoai/aethergate/apps/api/internal/platform"
	"github.com/topoai/aethergate/internal/ledger"
)

const testAdminToken = "test-admin-token-0123456789"

func billingRequest(t *testing.T, options Options, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("X-AetherGate-Actor", "ops@example.test")
	response := httptest.NewRecorder()
	options.Repository = platform.NewMemoryRepository()
	NewHandlerWithOptions(logger, options).ServeHTTP(response, request)
	return response
}

func TestBillingIsClosedWithoutTokenOrStore(t *testing.T) {
	store := ledger.NewMemory()
	for name, test := range map[string]struct {
		options Options
		token   string
		status  int
	}{
		"no store":      {Options{ServiceToken: testAdminToken}, testAdminToken, 503},
		"no token set":  {Options{Ledger: store}, "", 401},
		"weak token":    {Options{Ledger: store, ServiceToken: "short"}, "short", 401},
		"missing token": {Options{Ledger: store, ServiceToken: testAdminToken}, "", 401},
		"wrong token":   {Options{Ledger: store, ServiceToken: testAdminToken}, "x", 401},
		"right token":   {Options{Ledger: store, ServiceToken: testAdminToken}, testAdminToken, 200},
	} {
		if response := billingRequest(t, test.options, http.MethodGet, "/api/v1/billing/accounts", test.token, ""); response.Code != test.status {
			t.Errorf("%s: %d, want %d", name, response.Code, test.status)
		}
	}
}

func TestBillingWrites(t *testing.T) {
	billing := Options{Ledger: ledger.NewMemory(), ServiceToken: testAdminToken}
	topup := `{"organizationId":"org","kind":"topup","amountMicros":5000000,"idempotencyKey":"wire-1"}`
	for _, test := range []struct {
		name, path, body string
		status           int
	}{
		{"top up", "entries", topup, 201},
		{"repeat", "entries", topup, 201},
		{"same key, other amount", "entries", strings.Replace(topup, "5000000", "6", 1), 409},
		{"charges cannot be posted by hand", "entries", strings.Replace(strings.Replace(topup, "topup", "charge", 1), "wire-1", "x", 1), 422},
		{"negative top up", "entries", strings.Replace(strings.Replace(topup, "5000000", "-5", 1), "wire-1", "y", 1), 422},
		{"unknown field", "entries", `{"amount":1}`, 400},
		{"incomplete price", "prices", `{"modelId":"m","inputMicrosPerMillion":1,"outputMicrosPerMillion":1}`, 400},
		{"price", "prices", `{"modelId":"m","inputMicrosPerMillion":1,"cachedInputMicrosPerMillion":0,"outputMicrosPerMillion":1}`, 201},
		{"resolve unknown request", "requests/none/resolve", `{"action":"release","reason":"r"}`, 404},
		{"resolve without usage", "requests/none/resolve", `{"action":"settle"}`, 422},
	} {
		if response := billingRequest(t, billing, http.MethodPost, "/api/v1/billing/"+test.path, testAdminToken, test.body); response.Code != test.status {
			t.Errorf("%s: %d, want %d: %s", test.name, response.Code, test.status, response.Body)
		}
	}
	accounts, _ := billing.Ledger.Accounts(t.Context())
	if len(accounts) != 1 || accounts[0].BalanceMicros != 5_000_000 {
		t.Fatalf("unexpected accounts %+v", accounts)
	}
}
