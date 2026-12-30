package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/topoai/aethergate/apps/api/internal/identity"
	"github.com/topoai/aethergate/apps/api/internal/platform"
	"github.com/topoai/aethergate/internal/ledger"
)

type fakeSessions map[string]identity.Session

func (f fakeSessions) Session(_ context.Context, token string) (identity.Session, error) {
	session, found := f[token]
	if !found {
		return identity.Session{}, identity.ErrNoSession
	}
	return session, nil
}

func (f fakeSessions) AgentSession(ctx context.Context, token string) (identity.Session, error) {
	return f.Session(ctx, token)
}

func person(role identity.Role, organization string) identity.Session {
	name := string(role) + organization
	return identity.Session{Stage: identity.StageFull, Principal: identity.Principal{UserID: name, Email: name + "@example.test", Role: role, OrganizationID: organization}}
}

func gatedHandler(store ledger.Store) http.Handler {
	pending := person(identity.PlatformAdmin, "")
	pending.Stage = identity.StageVerifyMFA
	sessions := fakeSessions{
		"admin": person(identity.PlatformAdmin, ""), "finance": person(identity.Finance, ""), "pending": pending,
		"a-admin": person(identity.CustomerAdmin, "org_a"), "a-member": person(identity.CustomerMember, "org_a"),
		"stray": person(identity.CustomerAdmin, ""),
	}
	options := Options{Repository: platform.NewMemoryRepository(), Source: "test", Ledger: store}
	return newHandler(discardLogger(), options, &gate{logger: discardLogger(), sessions: sessions, serviceToken: testAdminToken})
}

func call(handler http.Handler, cookie, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if cookie != "" {
		request.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	}
	for index := 0; index < len(headers); index += 2 {
		request.Header.Set(headers[index], headers[index+1])
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// Reads the source, so that a route added without a rule fails here instead of
// answering 403 in production.
func TestEveryRouteHasExactlyOneRule(t *testing.T) {
	registered := map[string]bool{}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(`"((?:GET|POST|PUT|PATCH|DELETE) /[^"]*)"(?:, |:)`)
	for _, file := range files {
		if name := file.Name(); strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") && name != "access.go" && name != "operations.go" {
			source, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			for _, match := range pattern.FindAllStringSubmatch(string(source), -1) {
				registered[match[1]] = true
			}
		}
	}
	for route := range registered {
		if _, found := rules[route]; !found {
			t.Errorf("%s has no rule", route)
		}
	}
	for route := range rules {
		if !registered[route] {
			t.Errorf("the rule for %s has no route", route)
		}
	}
}

func TestNothingAnswersWithoutSignIn(t *testing.T) {
	handler := gatedHandler(ledger.NewMemory())
	for route, rule := range rules {
		if rule.level == levelPublic {
			continue
		}
		method, path, _ := strings.Cut(regexp.MustCompile(`\{\w+\}`).ReplaceAllString(route, "x"), " ")
		if response := call(handler, "", method, path, ""); response.Code != 401 {
			t.Errorf("%s without a session: %d", route, response.Code)
		}
		if response := call(handler, "stale", method, path, ""); response.Code != 401 {
			t.Errorf("%s with an unknown session: %d", route, response.Code)
		}
		if response := call(handler, "pending", method, path, ""); rule.level != levelPartial && response.Code != 401 {
			t.Errorf("%s before the second factor: %d", route, response.Code)
		}
		if response := call(handler, "stray", method, path, ""); rule.level == levelPermission && response.Code != 403 {
			t.Errorf("%s for a customer without organization: %d", route, response.Code)
		}
	}
}

func TestCustomersReachOnlyTheirRoutes(t *testing.T) {
	handler := gatedHandler(ledger.NewMemory())
	allowed := map[string]string{
		"GET /api/v1/api-keys": "a-admin a-member", "GET /api/v1/billing/requests": "a-admin a-member finance", "GET /api/v1/billing/prices": "a-admin a-member finance",
		"GET /api/v1/billing/accounts": "a-admin finance", "GET /api/v1/billing/entries": "a-admin finance",
		"POST /api/v1/billing/entries": "finance", "POST /api/v1/billing/prices": "finance", "POST /api/v1/billing/requests/{requestID}/resolve": "finance",
		"GET /api/v1/organizations": "finance", "GET /api/v1/organizations/{organizationID}": "finance",
		"POST /api/v1/api-keys": "a-admin", "POST /api/v1/api-keys/{apiKeyID}/revoke": "a-admin", "POST /api/v1/api-keys/{apiKeyID}/secret": "a-admin",
		"GET /api/v1/models": "a-admin", "GET /api/v1/workspaces": "a-admin", "POST /api/v1/workspaces": "a-admin", "GET /api/v1/projects": "a-admin", "POST /api/v1/projects": "a-admin",
		"GET /api/v1/agents": "a-admin", "POST /api/v1/agents": "a-admin", "POST /api/v1/agents/lookup": "a-admin", "POST /api/v1/agents/{agentID}/revoke": "a-admin", "GET /api/v1/agent-activity": "a-admin",
		"GET /api/v1/agent-requests": "a-admin finance", "POST /api/v1/agent-requests/{requestID}/approve": "a-admin finance", "POST /api/v1/agent-requests/{requestID}/reject": "a-admin finance",
	}
	for route, rule := range rules {
		if rule.level != levelPermission {
			continue
		}
		want := allowed[route]
		if strings.Contains(route, "/api/v1/users") {
			want = "a-admin"
		}
		method, path, _ := strings.Cut(regexp.MustCompile(`\{\w+\}`).ReplaceAllString(route, "x"), " ")
		for _, who := range []string{"finance", "a-admin", "a-member"} {
			got := call(handler, who, method, path, "{}").Code != 403
			if got != strings.Contains(want, who) {
				t.Errorf("%s as %s: allowed=%v", route, who, got)
			}
		}
	}
}

func TestCustomersSeeOnlyTheirOrganization(t *testing.T) {
	store := ledger.NewMemory()
	other := "org_b"
	for _, organization := range []string{"org_a", other} {
		if _, err := store.Post(t.Context(), ledger.PostInput{OrganizationID: organization, Kind: ledger.KindTopup, AmountMicros: 5, IdempotencyKey: organization, CreatedBy: "staff@example.test", Note: "internal"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, organization := range []*string{nil, &other} {
		if _, err := store.SetPrice(t.Context(), ledger.Price{ModelID: "m", OrganizationID: organization, InputMicrosPerMillion: 1, OutputMicrosPerMillion: 1, CreatedBy: "staff@example.test"}); err != nil {
			t.Fatal(err)
		}
	}
	handler := gatedHandler(store)
	for _, path := range []string{"billing/accounts", "billing/entries", "billing/requests", "billing/prices", "api-keys"} {
		response := call(handler, "a-admin", "GET", "/api/v1/"+path, "")
		if body := response.Body.String(); response.Code != 200 || strings.Contains(body, "org_b") || strings.Contains(body, "staff@") || strings.Contains(body, "internal") {
			t.Errorf("%s: %d %s", path, response.Code, body)
		}
		for _, query := range []string{"?organizationId=org_b", "?organizationId=", "?organizationId=org_a&organizationId=org_b"} {
			if response := call(handler, "a-admin", "GET", "/api/v1/"+path+query, ""); response.Code != 403 {
				t.Errorf("%s%s: %d %s", path, query, response.Code, response.Body)
			}
		}
	}
	if body := call(handler, "a-admin", "GET", "/api/v1/billing/entries", "").Body.String(); !strings.Contains(body, "org_a") {
		t.Errorf("own entries are missing: %s", body)
	}
	if body := call(handler, "finance", "GET", "/api/v1/billing/entries", "").Body.String(); !strings.Contains(body, "org_a") || !strings.Contains(body, "org_b") {
		t.Errorf("finance must see every customer: %s", body)
	}
}

func TestWritesAreSignedWithTheSession(t *testing.T) {
	store := ledger.NewMemory()
	handler := gatedHandler(store)
	response := call(handler, "finance", "POST", "/api/v1/billing/entries", `{"organizationId":"o","kind":"topup","amountMicros":5,"idempotencyKey":"k"}`, actorHeader, "someone@else.test")
	entries, _ := store.Entries(t.Context(), "o", 10)
	if response.Code != 201 || len(entries) != 1 || entries[0].CreatedBy != "finance@example.test" {
		t.Fatalf("%d %+v", response.Code, entries)
	}
	request := httptest.NewRequest("POST", "/", strings.NewReader(`{"CREATEDBY":"x","createdby":"y","name":"n"}`))
	if err := signBody(request, []string{"createdBy", "actorId"}, identity.Principal{UserID: "id", Email: "me@example.test"}); err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(request.Body)
	var values map[string]string
	if err := json.Unmarshal(body, &values); err != nil || len(values) != 3 || values["createdBy"] != "me@example.test" || values["actorId"] != "id" || values["name"] != "n" {
		t.Fatalf("%s", body)
	}
}

// A body that the gate and a handler could read differently would let a caller
// slip another organization or name past the gate.
func TestAnUnclearBodyIsRefused(t *testing.T) {
	handler := gatedHandler(ledger.NewMemory())
	const other = `"organizationId":"org_b","name":"N"`
	for route, rule := range rules {
		if len(rule.signed) == 0 {
			continue
		}
		method, path, _ := strings.Cut(regexp.MustCompile(`\{\w+\}`).ReplaceAllString(route, "x"), " ")
		callers := []string{"admin"}
		if slices.Contains(identity.CustomerAdmin.Permissions(), rule.permission) {
			callers = append(callers, "a-admin")
			for _, body := range []string{`{` + other + `}`, `{"ORGANIZATIONID":"org_b"}`, `{"organizationId":"org_a","organizationid":"org_b"}`, `{"organizationId":["org_b"]}`} {
				if response := call(handler, "a-admin", method, path, body); response.Code != 403 {
					t.Errorf("%s with %s: %d %s", route, body, response.Code, response.Body)
				}
			}
		}
		for _, who := range callers {
			for _, body := range []string{`{` + other + `} x`, `{` + other + `}{}`, `{` + other, `[{` + other + `}]`, `null`, `"x"`} {
				if response := call(handler, who, method, path, body); response.Code != 400 {
					t.Errorf("%s as %s with %s: %d %s", route, who, body, response.Code, response.Body)
				}
			}
		}
	}
	// Without a field to sign, the handler itself refuses it.
	if response := call(handler, "admin", "POST", "/api/v1/organizations", `{"name":"N"} {"name":"M"}`); response.Code != 400 {
		t.Errorf("two values in one body: %d %s", response.Code, response.Body)
	}
}

func TestOtherWebsitesCannotUseTheCookie(t *testing.T) {
	handler := gatedHandler(ledger.NewMemory())
	const path, body = "/api/v1/workspaces", `{"organizationId":"org_topoai","name":"N"}`
	if response := call(handler, "admin", "POST", path, body, "Sec-Fetch-Site", "cross-site", "Origin", "https://evil.test"); response.Code != 403 {
		t.Errorf("cross-site write: %d", response.Code)
	}
	if response := call(handler, "admin", "POST", path, body, "Sec-Fetch-Site", "same-origin", "Origin", "https://console.test"); response.Code != 201 {
		t.Errorf("same-origin write: %d %s", response.Code, response.Body)
	}
}

func TestServiceToken(t *testing.T) {
	handler := gatedHandler(ledger.NewMemory())
	const path, body = "/api/v1/workspaces", `{"organizationId":"org_topoai","name":"N"}`
	for name, test := range map[string]struct {
		headers []string
		status  int
	}{
		"named":       {[]string{"Authorization", "Bearer " + testAdminToken, actorHeader, "ops"}, 201},
		"unnamed":     {[]string{"Authorization", "Bearer " + testAdminToken}, 400},
		"wrong token": {[]string{"Authorization", "Bearer x", actorHeader, "ops"}, 401},
	} {
		if response := call(handler, "", "POST", path, body, test.headers...); response.Code != test.status {
			t.Errorf("%s: %d %s", name, response.Code, response.Body)
		}
	}
	unset := newHandler(discardLogger(), Options{Repository: platform.NewMemoryRepository()}, &gate{logger: discardLogger()})
	if response := call(unset, "", "GET", "/api/v1/workspaces", "", "Authorization", "Bearer "); response.Code != 401 {
		t.Errorf("an empty token matched an unset one: %d", response.Code)
	}
}
