// Package mock imitates a self-hosted, OpenAI-compatible inference service
// for contract tests and demos. Token counts are deterministic: one input token
// per 4 bytes of message JSON, of which half are cached when the last message
// contains "[cached]".
//
// Directives in the last message: [fail] returns 500, [busy] returns 429,
// [cut] drops the connection mid-stream, [nousage] omits usage, [slow] waits
// 200 ms per token, [tokens=N] sets the output length.
//
// It also imitates ModelDock, and the part of LiteLLM that forwards to it. See
// modeldock.go.
package mock

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

var tokensDirective = regexp.MustCompile(`\[tokens=(\d+)\]`)

type totals struct{ Requests, Input, Output atomic.Int64 }

// Handler serves the imitation API and its token totals on /stats.
func Handler() http.Handler {
	seen := &totals{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, map[string]any{"object": "list", "data": []any{map[string]string{"id": "mock-model", "object": "model"}}})
	})
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, map[string]int64{"requests": seen.Requests.Load(), "input": seen.Input.Load(), "output": seen.Output.Load()})
	})
	forward := registerModelDock(mux)
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if !forward(w, r) {
			chat(w, r, seen)
		}
	})
	return mux
}

func chat(w http.ResponseWriter, r *http.Request, seen *totals) {
	var request struct {
		Model               string            `json:"model"`
		Messages            []json.RawMessage `json:"messages"`
		Stream              bool              `json:"stream"`
		MaxTokens           int               `json:"max_tokens"`
		MaxCompletionTokens int               `json:"max_completion_tokens"`
	}
	if json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Messages) == 0 {
		reply(w, 400, map[string]any{"error": map[string]string{"message": "bad request", "type": "invalid_request_error"}})
		return
	}
	last := string(request.Messages[len(request.Messages)-1])
	if strings.HasSuffix(request.Model, "-no-usage") {
		last += "[nousage]"
	}
	seen.Requests.Add(1)
	if strings.Contains(last, "[fail]") {
		reply(w, 500, map[string]any{"error": map[string]string{"message": "mock failure", "type": "server_error"}})
		return
	}
	if strings.Contains(last, "[busy]") {
		reply(w, 429, map[string]any{"error": map[string]string{"message": "mock busy", "type": "rate_limit_error"}})
		return
	}
	input := 0
	for _, message := range request.Messages {
		input += len(message)
	}
	input = max(input/4, 1)
	output := 12
	if match := tokensDirective.FindStringSubmatch(last); match != nil {
		output, _ = strconv.Atoi(match[1])
	}
	if limit := max(request.MaxTokens, request.MaxCompletionTokens); limit > 0 {
		output = min(output, limit)
	}
	cached := 0
	if strings.Contains(last, "[cached]") {
		cached = input / 2
	}
	usage := map[string]any{"prompt_tokens": input, "completion_tokens": output, "total_tokens": input + output,
		"prompt_tokens_details": map[string]int{"cached_tokens": cached}}
	id := fmt.Sprintf("chatcmpl-mock-%d", time.Now().UnixNano())
	base := func(object string) map[string]any {
		return map[string]any{"id": id, "object": object, "created": time.Now().Unix(), "model": request.Model}
	}
	pause := func() {
		if strings.Contains(last, "[slow]") {
			time.Sleep(200 * time.Millisecond)
		}
	}
	count := func() { seen.Input.Add(int64(input)); seen.Output.Add(int64(output)) }

	if !request.Stream {
		for range output {
			pause()
		}
		body := base("chat.completion")
		body["choices"] = []any{map[string]any{"index": 0, "finish_reason": "stop",
			"message": map[string]string{"role": "assistant", "content": strings.Repeat("你好 ", output)}}}
		if !strings.Contains(last, "[nousage]") {
			body["usage"] = usage
		}
		count()
		reply(w, 200, body)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(body map[string]any) {
		encoded, _ := json.Marshal(body)
		fmt.Fprintf(w, "data: %s\n\n", encoded)
		w.(http.Flusher).Flush()
	}
	for index := range output {
		if r.Context().Err() != nil {
			return
		}
		if index == output/2 && strings.Contains(last, "[cut]") {
			panic(http.ErrAbortHandler)
		}
		pause()
		body := base("chat.completion.chunk")
		body["choices"] = []any{map[string]any{"index": 0, "delta": map[string]string{"role": "assistant", "content": "你好 "}, "finish_reason": nil}}
		send(body)
	}
	body := base("chat.completion.chunk")
	body["choices"] = []any{map[string]any{"index": 0, "delta": map[string]string{}, "finish_reason": "stop"}}
	send(body)
	if !strings.Contains(last, "[nousage]") {
		body = base("chat.completion.chunk")
		body["choices"], body["usage"] = []any{}, usage
		send(body)
	}
	count()
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
