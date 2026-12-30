package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// The commands themselves are tested against the real API in
// apps/api/internal/httpapi/cli_test.go.

func execute(t *testing.T, exit int, args ...string) string {
	t.Helper()
	var output bytes.Buffer
	if got := Run(args, &output, &output); got != exit {
		t.Fatalf("%v: exit code %d, want %d\n%s", args, got, exit, output.String())
	}
	return output.String()
}

// loggedIn stores a login for a server that answers with handler.
func loggedIn(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("AETHERGATE_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "credentials.json"))
	if err := (login{URL: server.URL, Token: "ag_agent_test", Code: "BCDF-GHJK", ExpiresAt: time.Now()}).save(); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, name string, content []byte) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(file, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{{}, {"help"}, {"--help"}} {
		if text := execute(t, 0, args...); !strings.Contains(text, "Rules for AI tools") {
			t.Errorf("%v: %s", args, text)
		}
	}
	execute(t, 2, "impotr")
	execute(t, 2, "login", "--ulr", "https://console.example.com")
	execute(t, 2, "login", "--url")
	execute(t, 2, "import")
	execute(t, 2, "save-key", "key_1")
	execute(t, 2, "save-key", "key_1", "--to", ".env", "--prefix", "lower case")
	values, rest, err := options([]string{"a", "--apply", "1", "b=--c", "--reason=x=y", "--example"}, "apply=", "reason=", "example")
	if err != nil || !reflect.DeepEqual(values, map[string]string{"apply": "1", "reason": "x=y", "example": "yes"}) || !reflect.DeepEqual(rest, []string{"a", "b=--c"}) {
		t.Errorf("%v %v %v", values, rest, err)
	}
}

func TestCredentialsNeedHTTPS(t *testing.T) {
	for given, want := range map[string]string{
		"https://console.example.com/ai-access?x=1": "https://console.example.com",
		"http://localhost:3000/":                    "http://localhost:3000",
		"http://127.0.0.1:3000":                     "http://127.0.0.1:3000",
		"http://[::1]:3000":                         "http://[::1]:3000",
		"http://console.example.com":                "",
		"http://localhost.example.com":              "",
		"http://10.0.0.5:3000":                      "",
		"https://user:pass@console.example.com":     "",
		"ftp://localhost":                           "",
		"console.example.com":                       "",
		"":                                          "",
	} {
		if got, err := consoleAddress(given); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q %v, want %q", given, got, err, want)
		}
	}
}

func TestCredentialStaysWithItsServer(t *testing.T) {
	thief := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("followed a redirect with %q", r.Header.Get("Authorization"))
	}))
	defer thief.Close()
	loggedIn(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, thief.URL, http.StatusTemporaryRedirect)
	})
	if text := execute(t, 1, "whoami"); !strings.Contains(text, "does not answer like AetherGate (HTTP 307)") {
		t.Error(text)
	}
	file, _ := credentialsFile()
	if about, err := os.Stat(file); err != nil || about.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("others can read the credentials: %v %v", about.Mode(), err)
	}
}

func TestAnswersFromSomethingElse(t *testing.T) {
	loggedIn(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<!DOCTYPE html>") })
	if text := execute(t, 1, "whoami"); !strings.Contains(text, "does not answer like AetherGate (HTTP 200)") {
		t.Error(text)
	}
}

func TestWaitingForAnApproval(t *testing.T) {
	approvalPoll = time.Millisecond
	calls := 0
	loggedIn(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls++; calls < 5 {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"code":"approval_pending","message":"..."}}`)
			return
		}
		fmt.Fprint(w, `{"data":{"organizationId":"org_1"}}`)
	})
	if text := execute(t, 3, "whoami"); !strings.Contains(text, "/ai-access and sign in") || !strings.Contains(text, "BCDF-GHJK") {
		t.Error(text)
	}
	if text := execute(t, 0, "whoami", "--wait"); calls != 5 || !strings.Contains(text, "org_1") {
		t.Errorf("%d calls: %s", calls, text)
	}
}

func TestRequestsAreBuiltFromFields(t *testing.T) {
	command := operation{Name: "x.y", Path: "/api/v1/things/{thingID}/parts", Fields: []field{
		{Name: "thingID", In: "path", Type: "string", Required: true}, {Name: "q", In: "query", Type: "string"}, {Name: "name", In: "body", Type: "string"},
		{Name: "count", In: "body", Type: "integer"}, {Name: "price", In: "body", Type: "number"}, {Name: "tags", In: "body", Type: "list"}}}
	path, body, err := command.request([]string{"thingID=a/../b?c", "q=R&D 研发", "name=x = y", "count=-3", "price=0.10", "tags= a,,b "})
	encoded, _ := json.Marshal(body)
	if err != nil || path != "things/a%2F..%2Fb%3Fc/parts?q=R%26D+%E7%A0%94%E5%8F%91" || string(encoded) != `{"count":-3,"name":"x = y","price":0.10,"tags":["a","b"]}` {
		t.Errorf("%s %s %v", path, encoded, err)
	}
	if _, body, err := command.request([]string{"thingID=1"}); body != nil || err != nil {
		t.Errorf("%v %v", body, err)
	}
	for _, arguments := range [][]string{{}, {"thingID="}, {"thingID=1", "thingID=2"}, {"thingID=1", "name"}, {"thingID=1", "other=2"},
		{"thingID=1", "count=1.5"}, {"thingID=1", "count=1e9999"}, {"thingID=1", "price=1/2"}, {"thingID=1", "price=NaN"}, {"thingID=1", "tags=,"}} {
		if path, body, err := command.request(arguments); err == nil {
			t.Errorf("%v: %s %v", arguments, path, body)
		}
	}
}

func TestPlansAreBoundToWhatWasShown(t *testing.T) {
	first := plan{company: "A", steps: []step{{mark: "+", text: "project"}}}
	id := first.id("https://console.example.com")
	for name, other := range map[string]string{
		"address": first.id("https://other.example.com"),
		"company": plan{company: "B", steps: first.steps}.id("https://console.example.com"),
		"steps":   plan{company: "A", steps: []step{{mark: "=", text: "project"}}}.id("https://console.example.com"),
	} {
		if other == id {
			t.Errorf("another %s has the same plan ID", name)
		}
	}
}

func TestImportFile(t *testing.T) {
	file, err := readImportFile(write(t, "example.json", []byte(exampleFile)))
	if err != nil || file.topUpMicros != 10_000_000_000 || file.Projects[0].RPM != 300 || !reflect.DeepEqual(file.Projects[0].Models, file.Models) || file.Projects[1].RPM != 600 {
		t.Errorf("%+v %v", file, err)
	}
	const chinese = `{"projects":[{"name":" 智能客服 ","models":["m"]}]}`
	utf16LE := []byte{0xFF, 0xFE}
	for _, unit := range utf16.Encode([]rune(chinese)) {
		utf16LE = append(utf16LE, byte(unit), byte(unit>>8))
	}
	for _, content := range [][]byte{[]byte(chinese), []byte("\ufeff" + chinese), utf16LE} {
		if file, err := readImportFile(write(t, "chinese.json", content)); err != nil || file.Projects[0].Name != "智能客服" {
			t.Errorf("%q: %+v %v", content[:4], file.Projects, err)
		}
	}
	for content, want := range map[string]string{
		"{\"projects\":[{\"name\":\"\xd6\xd0\"}]}":      "UTF-8",
		`{"projects":[],"colour":1}`:                    "colour",
		`{"projects":[{"name":"a","models":["m"]}]} {}`: "only one JSON object",
		`{}`:                          "projects: name at least one",
		`{"projects":[{"name":"a"}]}`: "projects[0]: name its models",
		`{"models":["m"],"projects":[{"name":"A"},{"name":"a "}]}`:                                "projects[1]: needs a name of its own",
		`{"models":["m"],"projects":[{"name":"a","rpm":-1}]}`:                                     "rpm cannot be negative",
		`{"models":["m"],"projects":[{"name":"a"}],"members":[{"email":"x@y.z","role":"owner"}]}`: "role must be",
		`{"models":["m"],"projects":[{"name":"a"}],"members":[{"email":"li","role":"admin"}]}`:    "needs an e-mail",
		`{"models":["m"],"projects":[{"name":"a"}],"topUp":{"amount":"0.0000001"}}`:               "topUp: amount",
		`{"models":["m"],"projects":[{"name":"a"}],"topUp":{"note":"no amount"}}`:                 "topUp: amount",
	} {
		if _, err := readImportFile(write(t, "bad.json", []byte(content))); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", content, err, want)
		}
	}
}

func TestAmountsAreExact(t *testing.T) {
	for amount, want := range map[string]int64{"1": 1_000_000, "10000.00": 10_000_000_000, "0.000001": 1, "0.1": 100_000, "9223372036854.775807": 9223372036854775807,
		"9223372036854.775808": 0, "0": 0, "0.00": 0, "-1": 0, "+1": 0, "1e3": 0, "1.0000001": 0, "": 0, ".": 0, "1.2.3": 0} {
		if got, err := micros(amount); got != want || (err == nil) != (want != 0) {
			t.Errorf("%q: %d %v, want %d", amount, got, err, want)
		}
	}
}

func TestSecretsStayOutOfGit(t *testing.T) {
	repository := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if output, err := exec.Command("git", append([]string{"-C", repository, "-c", "user.name=t", "-c", "user.email=t@example.test"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, output)
		}
	}
	git("init", "-q")
	for name, content := range map[string]string{".gitignore": "*.env\n", "tracked.env": "", "app/keep": ""} {
		if err := errors.Join(os.MkdirAll(filepath.Join(repository, "app"), 0o700), os.WriteFile(filepath.Join(repository, name), []byte(content), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-f", ".")
	asked := 0
	loggedIn(t, func(w http.ResponseWriter, _ *http.Request) {
		asked++
		fmt.Fprint(w, `{"secret":"s3cret","meta":{"edgeUrl":""}}`)
	})
	files := []string{filepath.Join(repository, "tracked.env"), filepath.Join(repository, "notes.txt"), filepath.Join(repository, "app", "settings.json")}
	// Links do not hide where a file really is. Windows may not allow to make them.
	folder, linked := filepath.Join(t.TempDir(), "folder"), filepath.Join(repository, "linked.env")
	if os.Symlink(filepath.Join(repository, "app"), folder) == nil && os.Symlink(files[0], linked) == nil {
		files = append(files, filepath.Join(folder, "settings.json"), linked)
	}
	for _, file := range files {
		if text := execute(t, 1, "save-key", "key_1", "--to", file); !strings.Contains(text, ".gitignore") {
			t.Errorf("%s: %s", file, text)
		}
	}
	already := write(t, ".env", []byte("export AETHERGATE_API_KEY = old\n"))
	if text := execute(t, 1, "save-key", "key_1", "--to", already); !strings.Contains(text, "already sets AETHERGATE_API_KEY") {
		t.Error(text)
	}
	if asked != 0 {
		t.Errorf("the secret was taken %d times for nothing", asked)
	}
	target := filepath.Join(repository, "app", "local.env")
	if text := execute(t, 0, "save-key", "key_1", "--to", target); strings.Contains(text, "s3cret") || !strings.Contains(text, "AETHERGATE_BASE_URL") {
		t.Error(text)
	}
	if saved, err := os.ReadFile(target); err != nil || string(saved) != "AETHERGATE_API_KEY=s3cret\n" {
		t.Errorf("%q %v", saved, err)
	}
}
