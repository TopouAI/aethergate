package modeldock

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/topoai/aethergate/apps/api/internal/platform"
	"github.com/topoai/aethergate/internal/ledger"
	"github.com/topoai/aethergate/internal/litellm"
	"github.com/topoai/aethergate/tools/mockllm/mock"
)

func TestNormalizeAddress(t *testing.T) {
	for address, want := range map[string]string{
		"https://dock.example.test":                          "https://dock.example.test/v1",
		" https://dock.example.test/ ":                       "https://dock.example.test/v1",
		"https://dock.example.test/v1/":                      "https://dock.example.test/v1",
		"https://dock.example.test/v1/models":                "https://dock.example.test/v1",
		"https://dock.example.test/v1/chat/completions":      "https://dock.example.test/v1",
		"http://dock:3000/openai/v1":                         "http://dock:3000/openai/v1",
		"http://10.0.0.5:3000/chat/completions":              "http://10.0.0.5:3000/v1",
		"dock.example.test":                                  "",
		"ftp://dock.example.test":                            "",
		"https://":                                           "",
		"https://user:password@dock.example.test/v1":         "",
		"https://dock.example.test/v1?key=x":                 "",
		"https://dock.example.test/v1#x":                     "",
		"":                                                   "",
		"javascript:alert(1)":                                "",
		"https://dock.example.test/v1/chat/completions#frag": "",
	} {
		got, err := normalizeAddress(address)
		var input InputError
		if got != want || (want == "") != errors.As(err, &input) {
			t.Errorf("%q became %q (%v), want %q", address, got, err, want)
		}
	}
}

func TestAskExplainsWhatIsWrong(t *testing.T) {
	followed := false
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	defer elsewhere.Close()
	status := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", elsewhere.URL)
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}
	}
	for name, test := range map[string]struct {
		handler http.HandlerFunc
		want    Problem
	}{
		"wrong key":                    {status(401, `{}`), KeyRefused},
		"forbidden":                    {status(403, `{}`), KeyRefused},
		"wrong path":                   {status(404, `{}`), NoModelList},
		"a website":                    {status(200, `<!doctype html><title>ModelDock</title>`), NoModelList},
		"an error in 200":              {status(200, `{"success":false,"message":"no"}`), NoModelList},
		"broken":                       {status(500, `{}`), Unavailable},
		"busy":                         {status(429, `{}`), Unavailable},
		"redirect":                     {status(302, ``), Redirected},
		"a key without models is fine": {status(200, `{"data":[]}`), ""},
		"slow":                         {func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, Timeout},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(test.handler)
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			if _, check := ask(ctx, server.URL, "key"); check.Problem != test.want || check.OK != (test.want == "") || check.OK == (check.Message != "") {
				t.Errorf("%+v, want %q", check, test.want)
			}
		})
	}
	if followed {
		t.Error("a redirect was followed, together with the key")
	}
	untrusted := httptest.NewTLSServer(status(200, `{"data":[]}`))
	defer untrusted.Close()
	untrusted.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	if _, check := ask(t.Context(), untrusted.URL, "key"); check.Problem != BadCertificate {
		t.Errorf("untrusted certificate: %+v", check)
	}
	untrusted.Close()
	if _, check := ask(t.Context(), untrusted.URL, "key"); check.Problem != Unreachable {
		t.Errorf("nobody listens: %+v", check)
	}
	for problem := range explanations {
		if len(problem.Error()) < 20 {
			t.Errorf("%q has no explanation", problem)
		}
	}
}

func TestStreamsUsage(t *testing.T) {
	const usage = `data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":0}}` + "\n\n"
	for name, test := range map[string]struct {
		status   int
		body     string
		reported bool
		failed   bool
	}{
		"in the last chunk":   {200, "data: {\"choices\":[{}],\"usage\":null}\n\n" + usage + "data: [DONE]\n\n", true, false},
		"missing":             {200, "data: {\"choices\":[{}]}\n\ndata: [DONE]\n\n", false, false},
		"not a stream":        {200, `{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1}}`, false, true},
		"cut off":             {200, usage, false, true},
		"model without right": {403, `{}`, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(body), `"include_usage":true`) {
					t.Errorf("request %s", body)
				}
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			reported, failure := streamsUsage(t.Context(), server.URL, "key", "m", nil)
			if reported != test.reported || (failure != "") != test.failed {
				t.Errorf("reported %v, failure %q", reported, failure)
			}
		})
	}
}

// setup is a real database, the mock ModelDock and the mock LiteLLM.
type setup struct {
	*testing.T
	*Service
	dock    string // ModelDock's address
	db      *pgx.Conn
	logs    *bytes.Buffer
	litellm *httptest.Server
}

func start(t *testing.T) *setup {
	t.Helper()
	database := os.Getenv("AETHERGATE_TEST_DATABASE_URL")
	if database == "" {
		t.Skip("AETHERGATE_TEST_DATABASE_URL is not set")
	}
	db, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(context.Background()) })
	s := &setup{T: t, db: db, logs: &bytes.Buffer{}}
	// The table has a single row, and other packages test it at the same time.
	s.exec(`SELECT pg_advisory_lock(4004)`)
	s.exec(`DELETE FROM modeldock_connection`)
	t.Cleanup(func() { _, _ = db.Exec(context.Background(), `DELETE FROM modeldock_connection`) })

	upstream := httptest.NewServer(mock.Handler())
	t.Cleanup(upstream.Close)
	s.dock = upstream.URL + "/modeldock/v1"
	s.litellm = httptest.NewServer(mock.Handler())
	t.Cleanup(s.litellm.Close)
	s.Service = s.service(s.litellm.URL, make([]byte, 32))
	return s
}

func (s *setup) service(litellmURL string, kek []byte) *Service {
	s.Helper()
	cipher, err := platform.NewEnvelopeCipher(kek, "test")
	if err != nil {
		s.Fatal(err)
	}
	service, err := Open(s.Context(), os.Getenv("AETHERGATE_TEST_DATABASE_URL"), cipher, litellmURL, "master", slog.New(slog.NewJSONHandler(s.logs, nil)))
	if err != nil {
		s.Fatal(err)
	}
	s.Cleanup(service.Close)
	return service
}

func (s *setup) exec(sql string, arguments ...any) {
	s.Helper()
	if _, err := s.db.Exec(s.Context(), sql, arguments...); err != nil {
		s.Fatal(err)
	}
}

func (s *setup) want(err, want error) {
	s.Helper()
	if !errors.Is(err, want) {
		s.Fatalf("got %v, want %v", err, want)
	}
}

func (s *setup) connect() Connection {
	s.Helper()
	connection, err := s.Save(s.Context(), s.dock, mock.ModelDockKey, "admin@example.test")
	s.want(err, nil)
	return connection
}

func TestConnectingChangingAndSwitching(t *testing.T) {
	s := start(t)
	ctx := t.Context()
	_, err := s.Connection(ctx)
	s.want(err, ErrNotConnected)
	_, err = s.Test(ctx)
	s.want(err, ErrNotConnected)
	_, err = s.SetEnabled(ctx, false, "admin")
	s.want(err, ErrNotConnected)

	first := s.connect()
	if !first.Enabled || !first.LastCheck.OK || first.LastCheck.ModelCount != 3 || first.UpdatedBy != "admin@example.test" || first.BaseURL != s.dock {
		t.Fatalf("connection %+v", first)
	}
	var stored string
	s.want(s.db.QueryRow(ctx, `SELECT to_jsonb(c)::text FROM modeldock_connection c`).Scan(&stored), nil)
	if strings.Contains(stored, mock.ModelDockKey) || strings.Contains(fmt.Sprintf("%+v", first), mock.ModelDockKey) {
		t.Fatal("the key is readable")
	}

	// Nothing that fails may change the working connection.
	for name, input := range map[string][2]string{
		"wrong key":      {s.dock, "another-key"},
		"wrong address":  {s.dock + "/nothing", mock.ModelDockKey},
		"no key":         {s.dock + "/", ""},
		"key with space": {s.dock, "Bearer " + mock.ModelDockKey},
	} {
		if _, err := s.Save(ctx, input[0], input[1], "admin"); err == nil {
			t.Errorf("%s was saved", name)
		}
	}
	unforwarded := s.service("http://127.0.0.1:1", make([]byte, 32))
	_, err = unforwarded.Save(ctx, s.dock, mock.ModelDockKey+"-2", "admin")
	s.want(err, LiteLLMFailed)
	_, err = s.service("", make([]byte, 32)).Save(ctx, s.dock, mock.ModelDockKey+"-2", "admin")
	s.want(err, LiteLLMMissing)
	if now, err := s.Connection(ctx); err != nil || now != first {
		t.Fatalf("the connection changed to %+v (%v)", now, err)
	}

	// Stopping must work while everything else is down.
	off, err := unforwarded.SetEnabled(ctx, false, "second@example.test")
	s.want(err, nil)
	if off.Enabled || off.UpdatedBy != "second@example.test" {
		t.Fatalf("switched off: %+v", off)
	}
	if s.connect().Enabled {
		t.Fatal("a new key switched ModelDock on again")
	}
	_, err = unforwarded.SetEnabled(ctx, true, "admin")
	s.want(err, LiteLLMFailed)
	if on, err := s.SetEnabled(ctx, true, "admin"); err != nil || !on.Enabled || !on.LastCheck.OK {
		t.Fatalf("switched on: %+v %v", on, err)
	}
	if logs := s.logs.String(); strings.Contains(logs, mock.ModelDockKey) || !strings.Contains(logs, "ModelDock connection saved") {
		t.Fatalf("logs: %s", logs)
	}
}

func TestTheKeyIsBoundToItsAddressAndToTheVault(t *testing.T) {
	s := start(t)
	ctx := t.Context()
	s.connect()
	other := s.service(s.litellm.URL, bytes.Repeat([]byte{1}, 32))
	if tested, err := other.Test(ctx); err != nil || tested.LastCheck.Problem != KeyUnreadable {
		t.Fatalf("with another vault key: %+v %v", tested.LastCheck, err)
	}
	if tested, err := s.Test(ctx); err != nil || !tested.LastCheck.OK {
		t.Fatalf("with the right one: %+v %v", tested.LastCheck, err)
	}
	called := false
	stranger := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer stranger.Close()
	s.exec(`UPDATE modeldock_connection SET base_url = $1`, stranger.URL)
	if tested, err := s.Test(ctx); err != nil || tested.LastCheck.Problem != KeyUnreadable || called {
		t.Fatalf("with a changed address: %+v %v, called %v", tested.LastCheck, err, called)
	}
	t.Setenv("AETHERGATE_VAULT_KEK", "")
	s.protector = platform.NewVaultProtector("postgresql")
	_, err := s.Save(ctx, s.dock, mock.ModelDockKey, "admin")
	s.want(err, VaultMissing)
}

func TestTestingRepairsALostLiteLLMEntry(t *testing.T) {
	s := start(t)
	ctx := t.Context()
	s.connect()
	id := "repair-" + ledger.NewID("")
	_, err := s.SetModel(ctx, Model{ID: id, Name: "mock-chat", Provider: "Mock", ContextWindow: 1000, MaxOutputTokens: 100}, false, "admin")
	s.want(err, nil)
	for name, repair := range map[string]func(*Service) error{
		"testing the connection": func(service *Service) error { _, err := service.Test(ctx); return err },
		"testing a model":        func(service *Service) error { _, err := service.TestModel(ctx, id); return err },
	} {
		fresh := httptest.NewServer(mock.Handler())
		defer fresh.Close()
		reset := s.service(fresh.URL, make([]byte, 32))
		request := func() error {
			_, _, err := reset.engine.Complete(ctx, litellm.Call{RequestID: "r", Model: id, ModelDock: "mock-chat",
				Fields: map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":"hi"}]`)}})
			return err
		}
		if request() == nil {
			t.Fatalf("%s: the request already worked before", name)
		}
		s.want(repair(reset), nil)
		s.want(request(), nil)
	}
}

func TestSellingModels(t *testing.T) {
	s := start(t)
	ctx := t.Context()
	_, err := s.Offered(ctx)
	s.want(err, ErrNotConnected)
	s.connect()
	offers, err := s.Offered(ctx)
	if err != nil || len(offers) != 3 || offers[2] != (Offer{Name: "vendor/mock-large", Provider: "Vendor"}) {
		t.Fatalf("offers %+v %v", offers, err)
	}
	money, err := ledger.OpenPostgres(ctx, os.Getenv("AETHERGATE_TEST_DATABASE_URL"), 2)
	s.want(err, nil)
	defer money.Close()
	id := "sold-" + ledger.NewID("")
	edge := func() string { // what the edge does with the model
		models, err := money.Models(ctx, []string{id})
		s.want(err, nil)
		if len(models) == 0 {
			return "unknown"
		}
		if models[0].Paused {
			return "paused"
		}
		if models[0].ModelDock == "" {
			return "own engine"
		}
		return fmt.Sprintf("%s up to %d of %d", models[0].ModelDock, models[0].MaxOutputTokens, models[0].ContextWindow)
	}
	step := func(want string) {
		t.Helper()
		if got := edge(); got != want {
			t.Fatalf("the edge sees %q, want %q", got, want)
		}
	}
	model := Model{ID: id, Name: "vendor/mock-large", Provider: "Vendor", ContextWindow: 1000, MaxOutputTokens: 100}

	// A self-hosted model leaves our servers only when somebody confirms it.
	s.exec(`INSERT INTO models (id, provider, display_name, context_window, max_output_tokens) VALUES ($1, 'us', 'Kept name', 500, 50)`, id)
	_, err = money.SetPrice(ctx, ledger.Price{ModelID: id, OutputMicrosPerMillion: 1, CreatedBy: "t"})
	s.want(err, nil)
	step("own engine")
	_, err = s.SetModel(ctx, model, false, "admin")
	s.want(err, ErrOwnEngine)
	step("own engine")
	_, err = s.SetModel(ctx, model, true, "admin")
	s.want(err, nil)
	step("vendor/mock-large up to 100 of 1000")
	model.MaxOutputTokens = 200
	_, err = s.SetModel(ctx, model, false, "admin")
	s.want(err, nil)
	step("vendor/mock-large up to 200 of 1000")
	var name string
	s.want(s.db.QueryRow(ctx, `SELECT display_name FROM models WHERE id = $1`, id).Scan(&name), nil)
	if name != "Kept name" {
		t.Errorf("the display name became %q", name)
	}
	if models, err := s.Models(ctx); err != nil || !contains(models, model) {
		t.Fatalf("models %+v %v", models, err)
	}

	_, err = s.SetEnabled(ctx, false, "admin")
	s.want(err, nil)
	step("paused")
	_, err = s.SetEnabled(ctx, true, "admin")
	s.want(err, nil)
	step("vendor/mock-large up to 200 of 1000")
	s.exec(`DELETE FROM modeldock_connection`)
	step("paused")
	s.connect()

	s.want(s.RemoveModel(ctx, id, "admin"), nil)
	step("unknown")
	s.want(s.RemoveModel(ctx, id, "admin"), ErrNotFound)
	s.exec(`UPDATE models SET status = 'active' WHERE id = $1`, id)
	step("own engine")

	// Nobody could use a model without a price, so nobody's requests move.
	unsold := model
	unsold.ID += "-unsold"
	s.exec(`INSERT INTO models (id, provider, display_name, context_window, max_output_tokens) VALUES ($1, 'us', 'Sample', 500, 50)`, unsold.ID)
	_, err = s.SetModel(ctx, unsold, false, "admin")
	s.want(err, nil)

	for _, bad := range []Model{
		{ID: "", Name: "n", Provider: "p", ContextWindow: 10, MaxOutputTokens: 1},
		{ID: "with space", Name: "n", Provider: "p", ContextWindow: 10, MaxOutputTokens: 1},
		{ID: "i", Name: "line\nbreak", Provider: "p", ContextWindow: 10, MaxOutputTokens: 1},
		{ID: "i", Name: "n", Provider: "p", ContextWindow: 10, MaxOutputTokens: 11},
		{ID: "i", Name: "n", Provider: "p", ContextWindow: 10, MaxOutputTokens: 0},
		{ID: "i", Name: "n", Provider: "p", ContextWindow: 3_000_000_000, MaxOutputTokens: 1},
	} {
		var input InputError
		if _, err := s.SetModel(ctx, bad, true, "admin"); !errors.As(err, &input) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func contains(models []Model, want Model) bool {
	for _, model := range models {
		if model == want {
			return true
		}
	}
	return false
}

func TestTestingAModel(t *testing.T) {
	s := start(t)
	ctx := t.Context()
	s.connect()
	for name, want := range map[string]ModelTest{
		"vendor/mock-large": {OK: true, ReportsUsage: true},
		"mock-no-usage":     {OK: true, ReportsUsage: false},
		"vanished":          {OK: false},
	} {
		id := "tested-" + ledger.NewID("")
		_, err := s.SetModel(ctx, Model{ID: id, Name: name, Provider: "Mock", ContextWindow: 1000, MaxOutputTokens: 100}, false, "admin")
		s.want(err, nil)
		got, err := s.TestModel(ctx, id)
		if err != nil || got.OK != want.OK || got.ReportsUsage != want.ReportsUsage || got.Message == "" || strings.Contains(got.Message, "mock") {
			t.Errorf("%s: %+v %v", name, got, err)
		}
		t.Log(name, got)
		s.want(s.RemoveModel(ctx, id, "admin"), nil)
	}
	_, err := s.TestModel(ctx, "never-sold")
	s.want(err, ErrNotFound)
	_, err = s.service("http://127.0.0.1:1", make([]byte, 32)).TestModel(ctx, "never-sold")
	s.want(err, ErrNotFound)
}
