package litellm

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSetModelDockCreatesTheEntryOnceAndThenChangesIt(t *testing.T) {
	var calls []string
	exists := false
	var entry struct {
		Name   string         `json:"model_name"`
		Params map[string]any `json:"litellm_params"`
		Info   struct{ ID string }
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer master" {
			t.Error("the master key is missing")
		}
		if r.Method == http.MethodPatch && !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		exists = true
		if err := json.NewDecoder(r.Body).Decode(&entry); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	client, err := New(server.URL, "master", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"first", "second"} {
		if err := client.SetModelDock(t.Context(), "https://modeldock.example.test/v1", key); err != nil {
			t.Fatal(err)
		}
		if entry.Name != "modeldock/*" || entry.Params["api_key"] != key || entry.Params["api_base"] != "https://modeldock.example.test/v1" {
			t.Fatalf("entry %+v", entry)
		}
		// Repeating a paid request, or pausing all models after one failure, is
		// LiteLLM's default.
		for _, name := range []string{"num_retries", "max_retries", "cooldown_time"} {
			if entry.Params[name] != 0.0 {
				t.Errorf("%s is %v", name, entry.Params[name])
			}
		}
	}
	if got := strings.Join(calls, ", "); got != "PATCH /model/modeldock/update, POST /model/new, PATCH /model/modeldock/update" {
		t.Fatalf("calls: %s", got)
	}
}

func TestSetModelDockFailuresDoNotRepeatTheKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.Copy(w, r.Body)
	}))
	defer server.Close()
	client, _ := New(server.URL, "master", time.Second)
	err := client.SetModelDock(t.Context(), "https://modeldock.example.test/v1", "very-secret")
	var failure *CallError
	if !errors.As(err, &failure) || failure.Status != 500 || strings.Contains(err.Error(), "very-secret") {
		t.Fatalf("error %v", err)
	}
	if err := (&Client{}).SetModelDock(t.Context(), "x", "y"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("without LiteLLM: %v", err)
	}
}
