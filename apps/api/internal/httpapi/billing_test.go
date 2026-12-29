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

func billingRequest(t *testing.T, billing Billing, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("X-AetherGate-Actor", "ops@example.test")
	response := httptest.NewRecorder()
	NewHandlerWithBilling(logger, platform.NewMemoryRepository(), "test", billing).ServeHTTP(response, request)
	return response
}

func TestBillingIsClosedWithoutTokenOrStore(t *testing.T) {
	store := ledger.NewMemory()
	for name, test := range map[string]struct {
		billing Billing
		token   string
		status  int
	}{
		"no store":      {Billing{AdminToken: testAdminToken}, testAdminToken, 503},
		"no token set":  {Billing{Store: store}, "", 503},
		"weak token":    {Billing{Store: store, AdminToken: "short"}, "short", 503},
		"missing token": {Billing{Store: store, AdminToken: testAdminToken}, "", 401},
		"wrong token":   {Billing{Store: store, AdminToken: testAdminToken}, "x", 401},
		"right token":   {Billing{Store: store, AdminToken: testAdminToken}, testAdminToken, 200},
	} {
		if response := billingRequest(t, test.billing, http.MethodGet, "/api/v1/billing/accounts", test.token, ""); response.Code != test.status {
			t.Errorf("%s: %d, want %d", name, response.Code, test.status)
		}
	}
}

func TestBillingWrites(t *testing.T) {
	billing := Billing{Store: ledger.NewMemory(), AdminToken: testAdminToken}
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
	accounts, _ := billing.Store.Accounts(t.Context())
	if len(accounts) != 1 || accounts[0].BalanceMicros != 5_000_000 {
		t.Fatalf("unexpected accounts %+v", accounts)
	}
}
