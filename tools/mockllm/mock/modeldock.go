package mock

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// ModelDockKey opens the imitation of ModelDock below /modeldock/v1. Keys that
// only start with it work too, so that tests can change the key.
const ModelDockKey = "mock-modeldock-key"

var modelDockModels = []map[string]string{
	{"id": "mock-chat", "object": "model", "owned_by": "Mock"},
	{"id": "mock-no-usage", "object": "model", "owned_by": "Mock"}, // never reports token counts
	{"id": "vendor/mock-large", "object": "model", "owned_by": "Vendor"},
}

// registerModelDock adds ModelDock with its totals on /modeldock/stats and the
// last request on /modeldock/last. It returns the imitation of LiteLLM's
// "modeldock/*" entry, which handles calls for models with that prefix.
func registerModelDock(mux *http.ServeMux) func(http.ResponseWriter, *http.Request) bool {
	var mu sync.Mutex
	var last struct {
		Key  string          `json:"key"`
		Body json.RawMessage `json:"body"`
	}
	seen := &totals{}
	guard := func(next func(w http.ResponseWriter, r *http.Request, key string)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !strings.HasPrefix(key, ModelDockKey) {
				refuse(w, http.StatusUnauthorized, "wrong key "+key)
				return
			}
			next(w, r, key)
		}
	}
	mux.HandleFunc("GET /modeldock/v1/models", guard(func(w http.ResponseWriter, _ *http.Request, _ string) {
		reply(w, 200, map[string]any{"object": "list", "data": modelDockModels})
	}))
	mux.HandleFunc("POST /modeldock/v1/chat/completions", guard(func(w http.ResponseWriter, r *http.Request, key string) {
		body, _ := io.ReadAll(r.Body)
		var request struct{ Model string }
		_ = json.Unmarshal(body, &request)
		if !slices.ContainsFunc(modelDockModels, func(model map[string]string) bool { return model["id"] == request.Model }) {
			refuse(w, http.StatusNotFound, "unknown model "+request.Model)
			return
		}
		mu.Lock()
		last.Key, last.Body = key, body
		mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(body))
		chat(w, r, seen)
	}))
	mux.HandleFunc("GET /modeldock/stats", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, map[string]int64{"requests": seen.Requests.Load(), "input": seen.Input.Load(), "output": seen.Output.Load()})
	})
	mux.HandleFunc("GET /modeldock/last", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reply(w, 200, last)
	})

	// LiteLLM: one entry that can be created and replaced, for any master key.
	var entry struct {
		Params struct {
			Base string `json:"api_base"`
			Key  string `json:"api_key"`
		} `json:"litellm_params"`
	}
	store := func(created bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if !created && entry.Params.Base == "" {
				refuse(w, http.StatusNotFound, "no such model")
				return
			}
			if json.NewDecoder(r.Body).Decode(&entry) != nil {
				refuse(w, http.StatusBadRequest, "bad request")
				return
			}
			reply(w, 200, entry) // the real one also repeats the settings
		}
	}
	mux.HandleFunc("GET /health/", func(w http.ResponseWriter, _ *http.Request) { reply(w, 200, map[string]string{"status": "ok"}) })
	mux.HandleFunc("PATCH /model/modeldock/update", store(false))
	mux.HandleFunc("POST /model/new", store(true))

	return func(w http.ResponseWriter, r *http.Request) bool {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var fields map[string]any
		_ = json.Unmarshal(body, &fields)
		public, _ := fields["model"].(string)
		name, found := strings.CutPrefix(public, "modeldock/")
		if !found {
			return false
		}
		mu.Lock()
		target := entry.Params
		mu.Unlock()
		if target.Base == "" {
			refuse(w, http.StatusBadRequest, "unknown model "+public)
			return true
		}
		fields["model"] = name
		delete(fields, "metadata")
		delete(fields, "disable_fallbacks")
		body, _ = json.Marshal(fields)
		request, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, target.Base+"/chat/completions", bytes.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+target.Key)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			refuse(w, http.StatusInternalServerError, err.Error())
			return true
		}
		defer response.Body.Close()
		w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
		w.WriteHeader(response.StatusCode)
		buffer := make([]byte, 32<<10)
		for {
			count, err := response.Body.Read(buffer)
			_, _ = w.Write(buffer[:count])
			w.(http.Flusher).Flush()
			if err == io.EOF {
				return true
			}
			if err != nil {
				panic(http.ErrAbortHandler) // pass a cut stream on as a cut stream
			}
		}
	}
}

func refuse(w http.ResponseWriter, status int, message string) {
	reply(w, status, map[string]any{"error": map[string]string{"message": message, "type": "mock_error"}})
}
