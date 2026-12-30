package httpapi

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/topoai/aethergate/apps/api/internal/identity"
	"github.com/topoai/aethergate/apps/cli"
	"github.com/topoai/aethergate/internal/ledger"
)

// terminal runs the real CLI against the real API and database, the way an AI
// tool does.
type terminal struct {
	*world
	store *ledger.Postgres
	url   string
}

func newTerminal(t *testing.T) terminal {
	t.Helper()
	w, store := newAgentWorld(t)
	server := httptest.NewServer(w.handler)
	t.Cleanup(server.Close)
	t.Setenv("AETHERGATE_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "login", "credentials.json"))
	return terminal{world: w, store: store, url: server.URL}
}

var (
	apiSecret = regexp.MustCompile(`ag_(live|agent)_[A-Za-z0-9_-]{10}`)
	userCode  = regexp.MustCompile(`[B-Z]{4}-[B-Z]{4}`)
	applyPlan = regexp.MustCompile(`--apply ([0-9a-f]{8})`)
)

func (c terminal) run(exit int, args ...string) string {
	c.t.Helper()
	var output bytes.Buffer
	if got := cli.Run(args, &output, &output); got != exit {
		c.t.Fatalf("%v: exit code %d, want %d\n%s", args, got, exit, output.String())
	}
	if apiSecret.MatchString(output.String()) {
		c.t.Errorf("%v prints a secret:\n%s", args, output.String())
	}
	return output.String()
}

// apply looks at the plan first, as people are asked to do.
func (c terminal) apply(args ...string) (plan, output string) {
	c.t.Helper()
	plan = c.run(0, args...)
	id := applyPlan.FindStringSubmatch(plan)
	if id == nil {
		c.t.Fatalf("no plan in:\n%s", plan)
	}
	return plan, c.run(0, append(args, "--apply", id[1])...)
}

func (c terminal) login(cookie, organization string) {
	c.t.Helper()
	code := userCode.FindString(c.run(0, "login", "--url", c.url, "--name", "Claude Code"))
	c.want(201, c.call(cookie, "POST", "agents", fmt.Sprintf(`{"code":%q,"organizationId":%q,"days":1}`, code, organization)))
}

func (c terminal) contains(output string, texts ...string) {
	c.t.Helper()
	for _, text := range texts {
		if !strings.Contains(output, text) {
			c.t.Errorf("%q is missing in:\n%s", text, output)
		}
	}
}

func (c terminal) file(name, content string) string {
	c.t.Helper()
	file := filepath.Join(c.t.TempDir(), name)
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		c.t.Fatal(err)
	}
	return file
}

func TestCLIImportsACompany(t *testing.T) {
	c := newTerminal(t)
	_, staff, _ := c.signIn("staff", identity.PlatformAdmin, "")
	c.contains(c.run(1, "whoami"), "Not logged in")
	code := userCode.FindString(c.run(0, "login", "--url", c.url+"/ai-access", "--name", "Claude Code"))
	c.contains(c.run(3, "whoami"), "Nobody has approved this login yet", c.url+"/ai-access", code)
	c.want(201, c.call(staff, "POST", "agents", fmt.Sprintf(`{"code":%q,"days":7}`, code)))
	c.contains(c.run(0, "whoami", "--wait"), c.mail("staff"), "may create one new company")

	company := "某某科技 " + c.id
	content := fmt.Sprintf(`{
		"company": {"name": %q, "region": "China East"}, "models": [%q],
		"projects": [{"name": "智能客服"}, {"name": "文档搜索", "rpm": 600}],
		"members": [{"email": %q, "name": "Li Ming", "role": "admin"}, {"email": %q, "role": "member"}],
		"topUp": {"amount": "10000.00", "note": "合同 2026-031"}}`, company, c.model(), c.mail("boss"), c.mail("dev"))
	file := c.file("company.json", content)
	plan := c.run(0, "import", file)
	c.contains(plan, `+ company    "`+company+`"`, `+ project    "智能客服"`, "600 requests per minute", "+ member     "+c.mail("boss")+" as admin", "? top-up     10000.00 yuan", "has no price yet", "Nothing has changed yet")
	c.contains(c.run(1, "import", file, "--apply", "00000000"), "is not the ID of this plan")
	c.contains(c.run(0, "whoami"), "may create one new company") // still nothing there

	_, done := c.apply("import", file)
	c.contains(done, `"`+company+`" is ready`, "https://api.example.test/v1", "approve the top-up", "(智能客服)", "(文档搜索)", "send password links to", c.url+"/ai-access")
	if strings.Contains(done, "save-key") {
		t.Errorf("staff collect keys in the Console:\n%s", done)
	}
	again := c.run(0, "import", file)
	c.contains(again, `= project    "智能客服" exists`, "= top-up     waits for an approval: Top up ¥10,000.00 for “"+company+"”")
	if strings.Contains(again, "  + ") || strings.Contains(again, "  ? ") {
		t.Errorf("a second import changes something:\n%s", again)
	}

	// Later additions continue from what exists.
	more := c.file("company.json", strings.Replace(content, `{"name": "文档搜索", "rpm": 600}`, `{"name": "文档搜索"}, {"name": "Reports"}`, 1))
	c.contains(c.run(1, "import", more, "--apply", applyPlan.FindStringSubmatch(plan)[1]), "is not the ID of this plan")
	added, _ := c.apply("import", more)
	if strings.Count(added, "  + ") != 2 {
		t.Errorf("want one project and one key:\n%s", added)
	}
	c.contains(c.run(1, "import", c.file("other.json", strings.Replace(content, company, "Other", 1))), "This login belongs to")

	keys := c.run(0, "run", "keys.list")
	if strings.Count(keys, `"id": "key_`) != 3 {
		t.Errorf("want 3 keys: %s", keys)
	}
	key := regexp.MustCompile(`key_\w[\w-]+`).FindString(keys)
	c.contains(c.run(1, "save-key", key, "--to", filepath.Join(t.TempDir(), ".env")), "Ask a person to do it in the Console")

	requests := c.run(0, "requests")
	c.contains(requests, `"status": "pending"`)
	request := regexp.MustCompile(`areq_[\w-]+`).FindString(requests)
	c.want(200, c.call(staff, "POST", "agent-requests/"+request+"/approve", ""))
	c.contains(c.run(0, "requests", request), `"status": "done"`)
	c.contains(c.run(0, "run", "billing.balance"), `"balanceMicros": 10000000000`)
	c.contains(c.run(0, "import", file), "top-up     is booked already")
}

func TestCLIRunsCommands(t *testing.T) {
	c := newTerminal(t)
	_, admin, _ := c.signIn("admin", identity.CustomerAdmin, c.org("a"))
	c.login(admin, "")
	for name := range strings.SplitSeq(c.run(0, "commands"), "\n") {
		if name, _, found := strings.Cut(name, " "); found && strings.Contains(name, ".") {
			c.contains(c.run(0, "commands", name), "aethergate ")
		}
	}
	c.contains(c.run(0, "commands", "keys.create"), "projectId", "required", "aethergate run keys.create projectId=... name=... models=...")

	plan, workspace := c.apply("run", "workspaces.create", "name=R&D")
	c.contains(plan, c.org("a"), "Create a workspace", `"R&D"`, "Nothing has changed yet")
	id := regexp.MustCompile(`ws_[\w-]+`).FindString(workspace)
	_, created := c.apply("run", "projects.create", "workspaceId="+id, "name=Search", "budgetUsd=12.5")
	project := regexp.MustCompile(`project_[\w-]+`).FindString(created)
	_, created = c.apply("run", "keys.create", "projectId="+project, "name=Search", "models="+c.model()+", ", "rpm=60")
	c.contains(created, `"rpm": 60`, `"secretIssued": false`)
	key := regexp.MustCompile(`key_[\w-]+`).FindString(created)

	c.contains(c.run(2, "run", "keys.create", "name=x"), "projectId is missing")
	c.contains(c.run(2, "run", "keys.create", "rpm=many"), "rpm must be of the type integer")
	c.contains(c.run(2, "run", "keys.create", "colour=red"), "has no field for")
	c.contains(c.run(2, "run", "keys.collect", "apiKeyID="+key), "save-key")
	c.contains(c.run(2, "run", "providers.create"), "There is no command")
	c.contains(c.run(0, "run", "keys.list", "status=active", "q=nothing-like-this"), "[]")
}

func TestCLISavesAKeyForADeveloper(t *testing.T) {
	c := newTerminal(t)
	_, admin, _ := c.signIn("admin", identity.CustomerAdmin, c.org("a"))
	c.login(admin, "")
	file := c.file("company.json", fmt.Sprintf(`{"projects": [{"name": "Search", "models": [%q]}]}`, c.model()))
	_, done := c.apply("import", file)
	key := regexp.MustCompile(`key_[\w-]+`).FindString(done)
	c.contains(done, "aethergate save-key KEY_ID --to .env")

	target := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(target, []byte("DEBUG=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.contains(c.run(0, "save-key", key, "--to", target, "--prefix=OPENAI"), "Wrote OPENAI_API_KEY")
	saved, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`^DEBUG=1\nOPENAI_API_KEY=(ag_live_[\w-]{43})\nOPENAI_BASE_URL=https://api\.example\.test/v1\n$`).FindSubmatch(saved)
	if found == nil {
		t.Fatalf("saved: %s", apiSecret.ReplaceAll(saved, []byte("SECRET")))
	}
	if caller, err := c.store.Authenticate(t.Context(), sha256.Sum256(found[1])); err != nil || caller.APIKeyID != key {
		t.Errorf("the saved key does not work: %v", err)
	}
	other := filepath.Join(t.TempDir(), "other.env")
	c.contains(c.run(1, "save-key", key, "--to", other), "already collected")
	if _, err := os.Stat(other); err == nil {
		t.Error("an empty file is left behind")
	}
	c.contains(c.run(0, "logout"), "Logged out")
	c.contains(c.run(1, "whoami"), "Not logged in")
}
