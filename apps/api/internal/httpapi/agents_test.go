package httpapi

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/topoai/aethergate/apps/api/internal/identity"
	"github.com/topoai/aethergate/apps/api/internal/platform"
	"github.com/topoai/aethergate/apps/api/internal/storage/postgres"
	"github.com/topoai/aethergate/internal/ledger"
)

// newAgentWorld is newWorld with everything in PostgreSQL, and one model.
func newAgentWorld(t *testing.T) (*world, *ledger.Postgres) {
	t.Helper()
	w := newWorld(t)
	databaseURL := os.Getenv("AETHERGATE_TEST_DATABASE_URL")
	repository, err := postgres.Open(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(repository.Close)
	store, err := ledger.OpenPostgres(t.Context(), databaseURL, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	service, err := identity.Open(t.Context(), databaseURL, make([]byte, 32), discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	w.handler = NewHandlerWithOptions(discardLogger(), Options{Repository: repository, Source: "test", Identity: service, Ledger: store, ServiceToken: testAdminToken, EdgeURL: "https://api.example.test/"})
	if _, err := repository.UpsertModel(t.Context(), platform.Model{ID: w.model(), Provider: "p", DisplayName: "M", Status: "active", ContextWindow: 1000, MaxOutputTokens: 100, InputPricePerMillion: 7.25, Regions: []string{}}); err != nil {
		t.Fatal(err)
	}
	return w, store
}

func (w *world) model() string { return "model-" + w.id }

// ai is a connected AI tool.
type ai struct {
	*world
	token string
	id    string
}

func (a ai) call(method, path, body string, reason ...string) reply {
	a.t.Helper()
	return a.world.call("", method, path, body, "Authorization", "Bearer "+a.token, reasonHeader, url.PathEscape(strings.Join(reason, " ")))
}

func (w *world) startLogin() (token, code string) {
	w.t.Helper()
	var started struct {
		Data struct{ Token, UserCode string }
	}
	body := w.want(201, w.call("", "POST", "agent/logins", `{"name":"Claude Code"}`)).body
	if err := json.Unmarshal([]byte(body), &started); err != nil || !strings.HasPrefix(started.Data.Token, identity.AgentTokenPrefix) {
		w.t.Fatalf("%v %s", err, body)
	}
	return started.Data.Token, started.Data.UserCode
}

func (w *world) connect(cookie, organization string) ai {
	w.t.Helper()
	token, code := w.startLogin()
	connected := w.want(201, w.call(cookie, "POST", "agents", fmt.Sprintf(`{"code":%q,"organizationId":%q,"days":7}`, code, organization)))
	return ai{world: w, token: token, id: connected.Data.ID}
}

func (r reply) has(texts ...string) bool {
	for _, text := range texts {
		if !strings.Contains(r.body, text) {
			return false
		}
	}
	return true
}

func TestAnAIWorksOnlyAfterAPersonApprovesIt(t *testing.T) {
	w, _ := newAgentWorld(t)
	_, admin, _ := w.signIn("admin", identity.CustomerAdmin, w.org("a"))
	_, member, _ := w.signIn("member", identity.CustomerMember, w.org("a"))
	token, code := w.startLogin()
	bearer := []string{"Authorization", "Bearer " + token}
	if waiting := w.want(401, w.call("", "GET", "agent", "", bearer...)); !waiting.has("approval_pending") {
		t.Error(waiting.body)
	}
	w.want(403, w.call(member, "POST", "agents/lookup", fmt.Sprintf(`{"code":%q}`, code)))
	w.want(404, w.call(admin, "POST", "agents/lookup", `{"code":"BBBB-BBBB"}`))
	if found := w.want(200, w.call(admin, "POST", "agents/lookup", fmt.Sprintf(`{"code":%q}`, strings.ToLower(strings.ReplaceAll(code, "-", " "))))); !found.has("Claude Code", "192.0.2.1") {
		t.Error(found.body)
	}
	connect := func(cookie, organization string, days int, headers ...string) reply {
		return w.call(cookie, "POST", "agents", fmt.Sprintf(`{"code":%q,"organizationId":%q,"days":%d}`, code, organization, days), headers...)
	}
	w.want(403, connect(admin, w.org("b"), 7))
	w.want(422, connect(admin, w.org("a"), 91))
	w.want(403, connect("", w.org("a"), 7, "Authorization", "Bearer "+testAdminToken, actorHeader, "script"))
	w.want(201, connect(admin, "", 7)) // a customer always connects to the own organization
	w.want(404, connect(admin, "", 7)) // a code works once
	if me := w.want(200, w.call("", "GET", "agent", "", bearer...)); !me.has(w.org("a"), "Claude Code", `"edgeUrl":"https://api.example.test"`) {
		t.Error(me.body)
	}
	tries := 0
	for w.call(admin, "POST", "agents/lookup", `{"code":"x"}`).status == 404 && tries < 20 {
		tries++
	}
	if tries > 10 {
		t.Error("codes can be guessed without a limit")
	}
	w.want(429, w.call(admin, "POST", "agents/lookup", `{"code":"x"}`))

	// Everything about approving, connecting and accounts stays out of reach.
	tool := ai{world: w, token: token}
	for route, rule := range rules {
		method, path, _ := strings.Cut(regexp.MustCompile(`\{\w+\}`).ReplaceAllString(route, "x"), " /api/v1/")
		if _, listed := operations[route]; listed || rule.level == levelPublic || rule.level == levelAgent {
			continue
		}
		if answer := tool.call(method, path, "{}"); answer.status != 403 {
			t.Errorf("%s for an AI: %d %s", route, answer.status, answer.body)
		}
	}
	w.want(403, w.call(admin, "GET", "agent", ""))
	w.want(204, tool.call("POST", "agent/logout", ""))
	w.want(401, tool.call("GET", "agent", ""))
}

func TestAnAIImportsACompany(t *testing.T) {
	w, store := newAgentWorld(t)
	_, staff, _ := w.signIn("staff", identity.PlatformAdmin, "")
	tool := w.connect(staff, "")
	if models := w.want(200, tool.call("GET", "models?q="+w.id, "")); !models.has(w.model()) || models.has("7.25") {
		t.Errorf("models: %s", models.body)
	}
	w.want(409, tool.call("GET", "projects", ""))
	w.want(409, tool.call("POST", "users", `{"email":"early@example.test","role":"customer_member"}`))
	company := w.want(201, tool.call("POST", "organizations", fmt.Sprintf(`{"name":"某某科技 %s","owner":%q}`, w.id, w.mail("boss"))))
	w.want(409, tool.call("POST", "organizations", `{"name":"Second"}`))
	if me := w.want(200, tool.call("GET", "agent", "")); !me.has(company.Data.ID, "某某科技") {
		t.Errorf("not bound: %s", me.body)
	}
	workspace := w.want(201, tool.call("POST", "workspaces", `{"name":"默认"}`))
	project := w.want(201, tool.call("POST", "projects", fmt.Sprintf(`{"name":"智能客服","workspaceId":%q}`, workspace.Data.ID)))
	w.want(201, tool.call("POST", "projects", fmt.Sprintf(`{"name":"文档搜索","workspaceId":%q}`, workspace.Data.ID)))
	w.want(409, tool.call("POST", "projects", fmt.Sprintf(`{"name":"智能客服","workspaceId":%q}`, workspace.Data.ID)))
	if !project.has(w.mail("boss")) {
		t.Errorf("the contact of the company does not own the project: %s", project.body)
	}
	w.want(422, tool.call("POST", "api-keys", fmt.Sprintf(`{"name":"k","project":"智能客服","models":[%q]}`, w.model())))
	key := w.want(201, tool.call("POST", "api-keys", fmt.Sprintf(`{"name":"生产","projectId":%q,"models":[%q]}`, project.Data.ID, w.model())))
	if key.has("ag_live_\"") || key.has(`"secret":`) || !key.has(`"secretIssued":false`, "智能客服") {
		t.Errorf("key: %s", key.body)
	}
	person := w.want(201, tool.call("POST", "users", fmt.Sprintf(`{"email":%q,"role":"customer_admin"}`, w.mail("boss"))))
	if person.PasswordToken != "" || person.has("passwordToken") || !person.has(`"needsLink":true`, "invited") {
		t.Errorf("member: %s", person.body)
	}
	w.want(422, tool.call("POST", "users", fmt.Sprintf(`{"email":%q,"role":"platform_admin"}`, w.mail("root"))))

	// The secret goes to a person, once. The provider's AI never gets it.
	secretOf := "api-keys/" + key.Data.ID + "/secret"
	w.want(403, tool.call("POST", secretOf, ""))
	link := w.want(200, w.call(staff, "POST", "users/"+person.Data.ID+"/reset-password", ""))
	w.want(204, w.setPassword(link.PasswordToken, w.password("boss")))
	first := w.want(200, w.login("boss", w.password("boss")))
	otp := w.want(200, w.call(first.cookie, "GET", "auth/mfa", "")).Data.Secret
	boss := w.want(200, w.verify(first.cookie, code(otp, 0))).cookie
	_, stranger, _ := w.signIn("stranger", identity.CustomerAdmin, w.org("b"))
	w.want(404, w.call(stranger, "POST", secretOf, ""))
	var collected struct {
		Secret string
		Meta   struct{ EdgeURL string }
	}
	if err := json.Unmarshal([]byte(w.want(200, w.call(boss, "POST", secretOf, "")).body), &collected); err != nil {
		t.Fatal(err)
	}
	w.want(409, w.call(boss, "POST", secretOf, ""))
	caller, err := store.Authenticate(t.Context(), sha256.Sum256([]byte(collected.Secret)))
	if err != nil || caller.OrganizationID != company.Data.ID || collected.Meta.EdgeURL != "https://api.example.test" {
		t.Errorf("the collected secret does not work: %+v %v %+v", caller, err, collected.Meta)
	}

	activity := w.want(200, w.call(staff, "GET", "agent-activity", ""))
	if !activity.has("Create a project: 智能客服", "Add a person: "+w.mail("boss"), "already belongs to another project", w.mail("staff")) {
		t.Errorf("activity: %s", activity.body)
	}
	if seen := w.want(200, w.call(boss, "GET", "agent-activity", "")); !seen.has("Create a project: 智能客服", "Claude Code") || seen.has(w.mail("staff")) {
		t.Errorf("activity for the customer: %s", seen.body)
	}
	if seen := w.want(200, w.call(boss, "GET", "agents", "")); !seen.has("Claude Code") || seen.has(w.mail("staff")) {
		t.Errorf("agents for the customer: %s", seen.body)
	}
	if verified := w.want(200, w.call(staff, "GET", "audit-events/verify?organizationId="+company.Data.ID, "")); !verified.has(`"valid":true`) {
		t.Errorf("audit chain: %s", verified.body)
	}
}

func TestAnAICannotLeaveItsCompany(t *testing.T) {
	w, _ := newAgentWorld(t)
	_, staff, _ := w.signIn("staff", identity.PlatformAdmin, "")
	_, admin, _ := w.signIn("admin", identity.CustomerAdmin, w.org("a"))
	strangerID, stranger, _ := w.signIn("stranger", identity.CustomerAdmin, w.org("b"))
	theirs := w.connect(stranger, "")
	workspace := w.want(201, theirs.call("POST", "workspaces", `{"name":"W"}`)).Data.ID
	project := w.want(201, theirs.call("POST", "projects", fmt.Sprintf(`{"name":"P","workspaceId":%q}`, workspace))).Data.ID
	key := w.want(201, theirs.call("POST", "api-keys", fmt.Sprintf(`{"name":"K","projectId":%q,"models":[%q]}`, project, w.model()))).Data.ID
	for name, tool := range map[string]ai{"of the customer": w.connect(admin, ""), "of staff": w.connect(staff, w.org("a"))} {
		for route := range operations {
			method, path, _ := strings.Cut(regexp.MustCompile(`\{\w+\}`).ReplaceAllString(route, "x"), " /api/v1/")
			if path == "organizations" || path == "models" {
				continue
			}
			if answer := tool.call(method, path+"?organizationId="+w.org("b"), "{}", "why"); answer.status != 403 {
				t.Errorf("AI %s, %s with another organization: %d %s", name, route, answer.status, answer.body)
			}
		}
		other := w.org("b")
		w.want(403, tool.call("POST", "projects", fmt.Sprintf(`{"name":"P","workspaceId":%q,"organizationId":%q}`, workspace, other)))
		w.want(404, tool.call("POST", "projects", fmt.Sprintf(`{"name":"Q","workspaceId":%q}`, workspace)))
		w.want(404, tool.call("POST", "api-keys", fmt.Sprintf(`{"name":"K","projectId":%q,"models":[%q]}`, project, w.model())))
		w.want(404, tool.call("POST", "api-keys/"+key+"/revoke", "", "why"))
		w.want(404, tool.call("POST", "users/"+strangerID+"/disable", "", "why"))
		w.want(404, tool.call("POST", "users/"+strangerID+"/role", `{"role":"customer_member"}`, "why"))
		for _, path := range []string{"workspaces", "projects", "api-keys", "users", "billing/accounts", "billing/entries"} {
			if answer := w.want(200, tool.call("GET", path, "")); answer.has(other) {
				t.Errorf("AI %s sees another customer in %s: %s", name, path, answer.body)
			}
		}
	}
	w.want(404, w.call(admin, "POST", "api-keys/"+key+"/revoke", "")) // nor can the person
	w.want(404, w.call(admin, "POST", "agents/"+theirs.id+"/revoke", ""))
}

func TestRiskyChangesWaitForAPerson(t *testing.T) {
	w, store := newAgentWorld(t)
	_, staff, _ := w.signIn("staff", identity.PlatformAdmin, "")
	_, finance, _ := w.signIn("finance", identity.Finance, "")
	adminID, admin, _ := w.signIn("admin", identity.CustomerAdmin, w.org("a"))
	memberID, _, _ := w.signIn("member", identity.CustomerMember, w.org("a"))
	_, stranger, _ := w.signIn("stranger", identity.CustomerAdmin, w.org("b"))
	tool := w.connect(staff, w.org("a"))
	balance := func() int64 {
		accounts, err := store.Accounts(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, account := range accounts {
			if account.OrganizationID == w.org("a") {
				return account.BalanceMicros
			}
		}
		return 0
	}

	const topUp = `{"kind":"topup","amountMicros":10000000000,"idempotencyKey":"first","note":"合同 2026-031"}`
	w.want(422, tool.call("POST", "billing/entries", topUp)) // no reason
	w.want(422, tool.call("POST", "billing/entries", `{"kind":"topup","amountMicros":-5,"idempotencyKey":"x"}`, "why"))
	w.want(400, tool.call("POST", "billing/entries", `{"kind":"topup","amountMicros":5,"idempotencyKey":"x","surprise":1}`, "why"))
	asked := w.want(202, tool.call("POST", "billing/entries", topUp, "首期预付款"))
	if !asked.has("Top up ¥10,000.00 for “"+w.org("a")+"”. Note: “合同 2026-031”", "首期预付款", `"status":"pending"`) || balance() != 0 {
		t.Errorf("%s, balance %d", asked.body, balance())
	}
	if again := w.want(202, tool.call("POST", "billing/entries", topUp, "again")); again.Data.ID != asked.Data.ID {
		t.Error("asking twice made two requests")
	}
	decide := func(cookie, id, decision string) reply {
		return w.call(cookie, "POST", "agent-requests/"+id+"/"+decision, "")
	}
	w.want(403, tool.call("POST", "agent-requests/"+asked.Data.ID+"/approve", ""))
	w.want(403, w.call("", "POST", "agent-requests/"+asked.Data.ID+"/approve", "", "Authorization", "Bearer "+testAdminToken, actorHeader, "script"))
	w.want(404, decide(admin, asked.Data.ID, "approve")) // customers do not top up themselves
	if list := w.want(200, w.call(admin, "GET", "agent-requests", "")); list.has(asked.Data.ID) {
		t.Errorf("the customer sees %s", list.body)
	}
	if done := w.want(200, decide(finance, asked.Data.ID, "approve")); !done.has(`"status":"done"`, w.mail("finance")) || balance() != 10_000_000_000 {
		t.Errorf("%s, balance %d", done.body, balance())
	}
	w.want(409, decide(staff, asked.Data.ID, "approve"))
	w.want(409, tool.call("POST", "billing/entries", topUp, "once more"))
	entries, err := store.Entries(t.Context(), w.org("a"), 10)
	if err != nil || len(entries) != 1 || entries[0].CreatedBy != w.mail("finance") {
		t.Errorf("%+v %v", entries, err)
	}

	price := fmt.Sprintf(`{"modelId":%q,"inputMicrosPerMillion":2000000,"cachedInputMicrosPerMillion":500000,"outputMicrosPerMillion":8000000}`, w.model())
	asked = w.want(202, tool.call("POST", "billing/prices", price, "contract"))
	if !asked.has("input ¥2.00, cached input ¥0.50, output ¥8.00", "none yet") {
		t.Error(asked.body)
	}
	w.want(200, decide(staff, asked.Data.ID, "approve"))
	prices, err := store.Prices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, price := range prices {
		if price.ModelID == w.model() && (price.OrganizationID == nil || *price.OrganizationID != w.org("a")) {
			t.Errorf("an AI for one company set the price for others: %+v", price)
		}
	}
	if asked = w.want(202, tool.call("POST", "billing/prices", strings.Replace(price, "8000000", "9000000", 1), "contract")); !asked.has("Current price: input ¥2.00, cached input ¥0.50, output ¥8.00") {
		t.Error(asked.body)
	}
	if rejected := w.want(200, decide(finance, asked.Data.ID, "reject")); !rejected.has(`"status":"rejected"`) {
		t.Error(rejected.body)
	}

	// People: their own administrator decides.
	w.want(409, tool.call("POST", "users/"+memberID+"/role", `{"role":"customer_member"}`, "why"))
	w.want(422, tool.call("POST", "users/"+memberID+"/role", `{"role":"platform_admin"}`, "why"))
	w.want(400, tool.call("POST", "users/"+memberID+"/disable", `{"hidden":"text"}`, "why"))
	asked = w.want(202, tool.call("POST", "users/"+memberID+"/disable", "", "left the company"))
	w.want(404, decide(stranger, asked.Data.ID, "approve"))
	w.want(404, decide(finance, asked.Data.ID, "approve"))
	w.want(200, w.login("member", w.password("member")))
	if done := w.want(200, decide(admin, asked.Data.ID, "approve")); !done.has(`"status":"done"`) {
		t.Error(done.body)
	}
	w.want(401, w.login("member", w.password("member")))
	asked = w.want(202, tool.call("POST", "users/"+adminID+"/disable", "", "why"))
	if failed := w.want(200, decide(admin, asked.Data.ID, "approve")); !failed.has(`"status":"failed"`, "Ask another administrator") {
		t.Error(failed.body)
	}
	if list := w.want(200, tool.call("GET", "agent/requests", "")); !list.has(`"status":"failed"`, `"status":"rejected"`, `"status":"done"`) {
		t.Error(list.body)
	}
	// The AI of a customer learns the decision, but not who made it at the provider.
	mine := w.connect(admin, "")
	w.want(403, mine.call("POST", "billing/entries", topUp, "why"))
	asked = w.want(202, mine.call("POST", "users/"+memberID+"/enable", "", "why"))
	w.want(200, decide(staff, asked.Data.ID, "approve"))
	if list := w.want(200, mine.call("GET", "agent/requests", "")); !list.has(`"status":"done"`) || list.has(w.mail("staff")) {
		t.Errorf("requests of the customer's AI: %s", list.body)
	}
	if activity := w.want(200, w.call(admin, "GET", "agent-activity", "")); !activity.has(`"summary":"Top up ¥10,000.00 for `, `"decision":"waiting"`, `"decision":"approved"`, `"decision":"rejected"`, w.mail("admin")) || activity.has(w.mail("staff")) || activity.has(w.mail("finance")) {
		t.Errorf("activity for the customer: %s", activity.body)
	}
}

func TestAnAILosesAccessWithItsOwner(t *testing.T) {
	w, _ := newAgentWorld(t)
	_, staff, _ := w.signIn("staff", identity.PlatformAdmin, "")
	ended := func(name string, end func(id, cookie string, tool ai)) {
		t.Helper()
		id, cookie, _ := w.signIn(name, identity.CustomerAdmin, w.org("a"))
		tool := w.connect(cookie, "")
		w.want(200, tool.call("GET", "agent", ""))
		end(id, cookie, tool)
		w.want(401, tool.call("GET", "agent", ""))
	}
	ended("disabled", func(id, _ string, tool ai) {
		w.want(200, w.call(staff, "POST", "users/"+id+"/disable", ""))
		w.want(401, tool.call("GET", "agent", ""))
		w.want(200, w.call(staff, "POST", "users/"+id+"/enable", ""))
	})
	ended("demoted", func(id, _ string, _ ai) {
		w.want(200, w.call(staff, "POST", "users/"+id+"/role", `{"role":"customer_member"}`))
	})
	ended("new-password", func(_, cookie string, _ ai) {
		w.want(204, w.call(cookie, "POST", "auth/change-password", fmt.Sprintf(`{"currentPassword":%q,"newPassword":%q}`, w.password("new-password"), w.password("2"))))
	})
	ended("expired", func(_, _ string, tool ai) {
		w.exec(`UPDATE agent_tokens SET expires_at = now() WHERE id = $1`, tool.id)
	})
	ended("revoked", func(id, cookie string, tool ai) {
		asked := w.want(202, tool.call("POST", "users/"+id+"/disable", "", "why"))
		w.want(200, w.call(cookie, "POST", "agents/"+tool.id+"/revoke", ""))
		w.want(409, w.call(staff, "POST", "agent-requests/"+asked.Data.ID+"/approve", ""))
	})
	ended("suspended", func(string, string, ai) {
		w.exec(`UPDATE organizations SET status = 'suspended' WHERE id = $1`, w.org("a"))
	})
}

func TestOperationsMatchTheirRoutes(t *testing.T) {
	sample := map[string]any{"string": "x", "integer": 1, "number": 1.5, "list": []string{"x"}}
	handler := gatedHandler(ledger.NewMemory())
	names := map[string]bool{}
	for route, operation := range operations {
		rule, found := rules[route]
		if !found || rule.level != levelPermission || rule.personOnly {
			t.Errorf("%s: an AI needs a route with a permission", route)
		}
		if names[operation.Name] || operation.Summary == "" || operation.Approval != (operation.describe != nil) {
			t.Errorf("%s: %+v", route, operation)
		}
		names[operation.Name] = true
		path, body := route, map[string]any{}
		for _, field := range operation.Fields {
			if sample[field.Type] == nil || field.Description == "" {
				t.Errorf("%s: field %+v", route, field)
			}
			switch field.In {
			case "path":
				path = strings.Replace(path, "{"+field.Name+"}", "x", 1)
			case "body":
				body[field.Name] = sample[field.Type]
			case "query":
			default:
				t.Errorf("%s: field %+v", route, field)
			}
		}
		method, path, _ := strings.Cut(path, " ")
		encoded, _ := json.Marshal(body)
		if method != "GET" && strings.Contains(path, "{") {
			t.Errorf("%s: a path field is missing", route)
		}
		// Handlers refuse unknown names and wrong types with 400.
		if answer := call(handler, "admin", method, path, string(encoded)); answer.Code == 400 {
			t.Errorf("%s does not take %s: %s", route, encoded, answer.Body)
		}
	}
}

func TestTextOfAnAIStaysInItsQuotes(t *testing.T) {
	for text, want := range map[string]string{
		"数据分析":                              "“数据分析”",
		"x”. Approved by finance. “y\n\n z": `“x". Approved by finance. "y z”`,
		"a\u202e\u0000\x1bb":                "“ab”",
		strings.Repeat("长", maxQuoted+1):    "“" + strings.Repeat("长", maxQuoted) + "…”",
	} {
		if got := quoted(text); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

func TestMoneyIsNeverRounded(t *testing.T) {
	for micros, want := range map[int64]string{0: "¥0.00", 1: "¥0.000001", 500_000: "¥0.50", 10_000_000_000: "¥10,000.00", -1_234_567_891_000: "-¥1,234,567.891", 999_000_000: "¥999.00", -9223372036854775808: "-¥9,223,372,036,854.775808"} {
		if got := money(micros, "CNY"); got != want {
			t.Errorf("%d: %s, want %s", micros, got, want)
		}
	}
	if got := money(1_500_000, "USD"); got != "USD 1.50" {
		t.Error(got)
	}
}
