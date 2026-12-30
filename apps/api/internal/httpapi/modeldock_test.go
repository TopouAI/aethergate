package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/topoai/aethergate/apps/api/internal/identity"
	"github.com/topoai/aethergate/apps/api/internal/modeldock"
	"github.com/topoai/aethergate/apps/api/internal/platform"
	"github.com/topoai/aethergate/internal/ledger"
	"github.com/topoai/aethergate/tools/mockllm/mock"
)

func TestModelDockOverHTTPNeverShowsTheKey(t *testing.T) {
	url := os.Getenv("AETHERGATE_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("AETHERGATE_TEST_DATABASE_URL is not set")
	}
	db, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	// The connection is a single row, and other packages test it at the same time.
	for _, sql := range []string{`SELECT pg_advisory_lock(4004)`, `DELETE FROM modeldock_connection`} {
		if _, err := db.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	defer db.Exec(context.Background(), `DELETE FROM modeldock_connection`)
	upstream := httptest.NewServer(mock.Handler())
	defer upstream.Close()
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	service, err := modeldock.Open(t.Context(), url, platform.NewVaultProtector("development-memory"), upstream.URL, "master", logger)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	handler := newHandler(logger, Options{Repository: platform.NewMemoryRepository(), Source: "test", ModelDock: service},
		&gate{logger: logger, sessions: fakeSessions{"admin": person(identity.PlatformAdmin, "")}})

	id := "http-" + ledger.NewID("")
	model := fmt.Sprintf(`{"id":%q,"name":"vendor/mock-large","provider":"Vendor","contextWindow":1000,"maxOutputTokens":100}`, id)
	named := fmt.Sprintf(`{"id":%q}`, id)
	own := strings.Replace(model, id, id+"-own", 1)
	for _, sql := range []string{
		`INSERT INTO models (id, display_name, provider, status, context_window, max_output_tokens) VALUES ($1, $1, 'TopoAI', 'active', 1000, 100)`,
		`INSERT INTO model_prices (id, model_id, input_micros_per_million, cached_input_micros_per_million, output_micros_per_million, created_by) VALUES ($1, $1, 1, 1, 1, 't')`,
	} {
		if _, err := db.Exec(t.Context(), sql, id+"-own"); err != nil {
			t.Fatal(err)
		}
	}
	settings := func(key string) string {
		return fmt.Sprintf(`{"baseUrl":%q,"key":%q}`, upstream.URL+"/modeldock", key) // no /v1: the normalizer leaves other paths alone
	}
	complete := fmt.Sprintf(`{"baseUrl":%q,"key":%q}`, upstream.URL+"/modeldock/v1/models", mock.ModelDockKey)
	for _, step := range []struct {
		call, body string
		status     int
		want       string
	}{
		{"GET modeldock", ``, 200, `"connection":null`},
		{"GET modeldock/offers", ``, 409, `modeldock_not_connected`},
		{"POST modeldock/test", ``, 409, `modeldock_not_connected`},
		{"PUT modeldock", settings(mock.ModelDockKey), 422, `modeldock_no_model_list`},
		{"PUT modeldock", strings.Replace(complete, mock.ModelDockKey, "wrong-secret", 1), 422, `modeldock_key_refused`},
		{"PUT modeldock", `{"baseUrl":"nonsense","key":"x"}`, 422, `invalid_input`},
		{"PUT modeldock", `{"baseUrl":"https://x.example.test","key":"x","enabled":true}`, 400, `invalid_json`},
		{"PUT modeldock", complete, 200, `"enabled":true`},
		{"GET modeldock", ``, 200, `"updatedBy":"platform_admin@example.test"`},
		{"POST modeldock/test", ``, 200, `"modelCount":3`},
		{"GET modeldock/offers", ``, 200, `"name":"vendor/mock-large"`},
		{"PUT modeldock/models", `{"id":"x"}`, 422, `invalid_input`},
		{"PUT modeldock/models", model, 200, id},
		{"GET modeldock", ``, 200, id},
		{"PUT modeldock/models", own, 409, `model_on_own_engine`},
		{"PUT modeldock/models", strings.Replace(own, `}`, `,"move":true}`, 1), 200, id + "-own"},
		{"POST modeldock/models/test", named, 200, `"reportsUsage":true`},
		{"POST modeldock/disable", ``, 200, `"enabled":false`},
		{"POST modeldock/enable", ``, 200, `"enabled":true`},
		{"POST modeldock/models/remove", named, 200, id},
		{"POST modeldock/models/remove", named, 404, `model_not_found`},
		{"POST modeldock/models/test", named, 404, `model_not_found`},
	} {
		method, path, _ := strings.Cut(step.call, " ")
		response := call(handler, "admin", method, "/api/v1/"+path, step.body)
		body := response.Body.String()
		if response.Code != step.status || !strings.Contains(body, step.want) {
			t.Fatalf("%s %s: %d %s", step.call, step.body, response.Code, body)
		}
		if strings.Contains(body, mock.ModelDockKey) || strings.Contains(body, "wrong-secret") {
			t.Fatalf("%s shows the key: %s", step.call, body)
		}
	}
	if text := logs.String(); strings.Contains(text, mock.ModelDockKey) || strings.Contains(text, "wrong-secret") || !strings.Contains(text, "platform_admin@example.test") {
		t.Fatalf("logs: %s", text)
	}
}
