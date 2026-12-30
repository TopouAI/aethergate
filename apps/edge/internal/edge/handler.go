// Package edge is the only customer-facing entry point for model calls. It
// authenticates the key, holds the maximum cost, forwards the call and settles
// the actual usage. It never stores prompts or answers.
package edge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/topoai/aethergate/internal/ledger"
	"github.com/topoai/aethergate/internal/litellm"
)

type Config struct {
	MaxBodyBytes   int64
	RequestTimeout time.Duration
	// DrainTimeout is how long a call may keep running after its customer
	// disconnects, so that its real usage can still be read and charged.
	DrainTimeout time.Duration
}

func DefaultConfig() Config {
	return Config{MaxBodyBytes: 8 << 20, RequestTimeout: 10 * time.Minute, DrainTimeout: time.Minute}
}

type Server struct {
	logger *slog.Logger
	store  ledger.Store
	engine *litellm.Engine
	config Config
}

func New(logger *slog.Logger, store ledger.Store, engine *litellm.Engine, config Config) *Server {
	return &Server{logger: logger, store: store, engine: engine, config: config}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "aethergate-edge"})
	})
	mux.HandleFunc("GET /readyz", s.ready)
	mux.HandleFunc("GET /v1/models", s.models)
	mux.HandleFunc("POST /v1/chat/completions", s.chat)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "This endpoint is not available.")
	})
	return mux
}

// SweepStale periodically hands abandoned holds, such as those of a crashed
// edge, to review.
func (s *Server) SweepStale(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		count, err := s.store.ExpireStale(ctx)
		if err != nil && ctx.Err() == nil {
			s.logger.Error("stale reservation sweep failed", "error", err)
		} else if count > 0 {
			s.logger.Warn("stale reservations need review", "count", count)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	checks := map[string]string{"ledger": "ok", "engine": "ok"}
	status := http.StatusOK
	if err := s.store.Ping(ctx); err != nil {
		checks["ledger"], status = "unavailable", http.StatusServiceUnavailable
	}
	if err := s.engine.Ready(ctx); err != nil {
		checks["engine"], status = "unavailable", http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]any{"checks": checks})
}

func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (ledger.Caller, bool) {
	scheme, secret, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	secret = strings.TrimSpace(secret)
	if !strings.EqualFold(scheme, "bearer") || secret == "" {
		writeError(w, http.StatusUnauthorized, "invalid_api_key", "Provide an API key as a Bearer token.")
		return ledger.Caller{}, false
	}
	caller, err := s.store.Authenticate(r.Context(), sha256.Sum256([]byte(secret)))
	if errors.Is(err, ledger.ErrNotFound) {
		writeError(w, http.StatusUnauthorized, "invalid_api_key", "The API key is invalid, expired or revoked.")
		return ledger.Caller{}, false
	}
	if err != nil {
		s.logger.Error("authentication unavailable", "error", err)
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "The service is temporarily unavailable.")
		return ledger.Caller{}, false
	}
	return caller, true
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	models, err := s.store.Models(r.Context(), caller.Models)
	if err != nil {
		s.logger.Error("model lookup failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "The service is temporarily unavailable.")
		return
	}
	data := make([]map[string]any, 0, len(models))
	for _, model := range models {
		if model.Paused {
			continue
		}
		data = append(data, map[string]any{"id": model.ID, "object": "model", "owned_by": model.Provider,
			"context_window": model.ContextWindow, "max_output_tokens": model.MaxOutputTokens})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	requestID := ledger.NewID("req_")
	w.Header().Set("X-Request-ID", requestID)
	caller, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.config.MaxBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "The request body is too large.")
		} else {
			writeError(w, http.StatusBadRequest, "invalid_request", "The request body could not be read.")
		}
		return
	}
	request, err := parseChat(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var model ledger.Model
	if caller.Allows(request.model) {
		models, err := s.store.Models(r.Context(), []string{request.model})
		if err != nil {
			s.logger.Error("model lookup failed", "request_id", requestID, "error", err)
			writeError(w, http.StatusServiceUnavailable, "service_unavailable", "The service is temporarily unavailable.")
			return
		}
		if len(models) == 1 {
			model = models[0]
		}
	}
	if model.ID == "" {
		writeError(w, http.StatusNotFound, "model_not_found", "The model does not exist or this key may not use it.")
		return
	}
	if model.Paused {
		writeError(w, http.StatusServiceUnavailable, "model_unavailable", "This model is temporarily unavailable.")
		return
	}
	maxInput, maxOutput, err := request.limits(model)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	_, err = s.store.Reserve(r.Context(), ledger.ReserveInput{RequestID: requestID, Caller: caller, ModelID: model.ID,
		Stream: request.stream, MaxInputTokens: maxInput, MaxOutputTokens: maxOutput,
		TTL: s.config.RequestTimeout + s.config.DrainTimeout + time.Minute})
	if err != nil {
		s.rejectReservation(w, requestID, err)
		return
	}

	// From here on every path must end in finish.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), s.config.RequestTimeout)
	defer cancel()
	stopWatching := context.AfterFunc(r.Context(), func() { time.AfterFunc(s.config.DrainTimeout, cancel) })
	defer stopWatching()

	result := outcome{requestID: requestID, started: started, status: ledger.StatusNeedsReview, reason: "edge_panic", engine: "own"}
	if model.ModelDock != "" {
		result.engine = "modeldock"
	}
	defer func() { s.finish(&result) }()
	call := litellm.Call{RequestID: requestID, Model: model.ID, ModelDock: model.ModelDock, Stream: request.stream, Fields: request.fields}
	if request.stream {
		s.stream(ctx, w, r, call, request.includeUsage, &result)
	} else {
		s.complete(ctx, w, call, &result)
	}
}

func (s *Server) rejectReservation(w http.ResponseWriter, requestID string, err error) {
	switch {
	case errors.Is(err, ledger.ErrInsufficientBalance), errors.Is(err, ledger.ErrNoAccount):
		writeError(w, http.StatusPaymentRequired, "insufficient_balance", "The available balance does not cover the maximum cost of this request. Top up or lower max_tokens.")
	case errors.Is(err, ledger.ErrRateLimited):
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusTooManyRequests, "rate_limit_exceeded", "This key has reached its per-minute limit.")
	case errors.Is(err, ledger.ErrNoPrice):
		// Selling without a price would give the call away.
		s.logger.Error("model has no price", "request_id", requestID)
		writeError(w, http.StatusServiceUnavailable, "model_not_priced", "This model is not available for sale yet.")
	default:
		s.logger.Error("reservation failed", "request_id", requestID, "error", err)
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "The service is temporarily unavailable.")
	}
}

type outcome struct {
	requestID  string
	started    time.Time
	firstToken time.Duration
	status     string
	reason     string
	engine     string
	usage      litellm.Usage
}

func (o *outcome) settle(usage litellm.Usage) {
	o.status, o.reason, o.usage = ledger.StatusSettled, "", usage
}
func (o *outcome) release(reason string) { o.status, o.reason = ledger.StatusReleased, reason }
func (o *outcome) review(reason string)  { o.status, o.reason = ledger.StatusNeedsReview, reason }

func (s *Server) complete(ctx context.Context, w http.ResponseWriter, call litellm.Call, result *outcome) {
	body, usage, err := s.engine.Complete(ctx, call)
	if err != nil {
		s.fail(w, err, result)
		return
	}
	result.firstToken = time.Since(result.started)
	if usage != nil {
		result.settle(*usage)
	} else {
		result.review("usage_missing")
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(withModel(body, call.Model))
}

func (s *Server) stream(ctx context.Context, w http.ResponseWriter, r *http.Request, call litellm.Call, includeUsage bool, result *outcome) {
	stream, err := s.engine.Stream(ctx, call)
	if err != nil {
		s.fail(w, err, result)
		return
	}
	defer stream.Close()
	writer := &eventWriter{w: w, control: http.NewResponseController(w), client: r.Context()}
	var usage *litellm.Usage
	for {
		event, err := stream.Next()
		if err != nil {
			var callError *litellm.CallError
			switch {
			case errors.Is(err, io.EOF) && usage != nil:
				result.settle(*usage)
				writer.send([]byte("[DONE]"))
			case errors.Is(err, io.EOF):
				result.review("usage_missing")
				writer.send([]byte("[DONE]"))
			case errors.As(err, &callError):
				// The engine reported a failure: the customer does not pay for it.
				if !writer.started {
					s.fail(w, err, result)
					return
				}
				result.release("stream_failed")
				writer.send(errorBody("upstream_error", "The model failed before finishing. This request is not charged."))
			case usage != nil:
				result.settle(*usage)
			default:
				result.review("stream_interrupted")
				if !writer.started {
					writeError(w, http.StatusBadGateway, "upstream_error", "The model service interrupted the response.")
					return
				}
				writer.send(errorBody("upstream_error", "The model service interrupted the response."))
			}
			return
		}
		if event.Usage != nil {
			usage = event.Usage
		}
		if event.UsageOnly && !includeUsage {
			continue // clients that did not ask for it may not expect empty choices
		}
		if !writer.started {
			result.firstToken = time.Since(result.started)
		}
		writer.send(withModel(event.Data, call.Model))
	}
}

// fail answers a call that produced nothing, which is never charged.
func (s *Server) fail(w http.ResponseWriter, err error, result *outcome) {
	code, status := "unknown", 0
	var callError *litellm.CallError
	if errors.As(err, &callError) {
		code, status = callError.Code, callError.Status
	}
	result.release("upstream_" + code)
	s.logger.Warn("upstream call failed", "request_id", result.requestID, "code", code, "status", status)
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		writeError(w, http.StatusBadRequest, "invalid_request", "The model rejected the request. Check its parameters and length.")
	case http.StatusTooManyRequests:
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "model_overloaded", "The model is busy. Try again shortly.")
	case http.StatusGatewayTimeout, http.StatusRequestTimeout:
		writeError(w, http.StatusGatewayTimeout, "upstream_timeout", "The model did not answer in time.")
	default:
		writeError(w, http.StatusBadGateway, "upstream_error", "The model service is unavailable.")
	}
}

var settleBackoff = []time.Duration{0, 100 * time.Millisecond, 500 * time.Millisecond, 2 * time.Second, 5 * time.Second}

// finish records the outcome. It ignores the customer's connection state and
// retries, because the call has already happened. If the ledger stays down the
// hold remains and the sweep moves it to review; the log line keeps the usage.
func (s *Server) finish(result *outcome) {
	timing := ledger.Timing{Latency: time.Since(result.started), FirstToken: result.firstToken}
	var err error
	for _, wait := range settleBackoff {
		time.Sleep(wait)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		switch result.status {
		case ledger.StatusSettled:
			_, err = s.store.Settle(ctx, result.requestID, ledger.Usage{InputTokens: result.usage.Input,
				CachedInputTokens: result.usage.CachedInput, OutputTokens: result.usage.Output, ReasoningTokens: result.usage.Reasoning}, timing, "edge")
		case ledger.StatusReleased:
			_, err = s.store.Release(ctx, result.requestID, result.reason, timing)
		default:
			_, err = s.store.MarkForReview(ctx, result.requestID, result.reason, timing)
		}
		cancel()
		if err == nil || errors.Is(err, ledger.ErrNotOpen) || errors.Is(err, ledger.ErrInvalid) || errors.Is(err, ledger.ErrNotFound) {
			break
		}
	}
	attributes := []any{"request_id", result.requestID, "engine", result.engine, "outcome", result.status, "reason", result.reason,
		"input_tokens", result.usage.Input, "cached_input_tokens", result.usage.CachedInput, "output_tokens", result.usage.Output,
		"latency_ms", timing.Latency.Milliseconds(), "first_token_ms", timing.FirstToken.Milliseconds()}
	if err != nil {
		s.logger.Error("request outcome not recorded", append(attributes, "error", err)...)
		return
	}
	s.logger.Info("request finished", attributes...)
}

// eventWriter stops writing once the customer is gone, but never stops the
// caller from reading the rest of the upstream stream.
type eventWriter struct {
	w       http.ResponseWriter
	control *http.ResponseController
	client  context.Context
	started bool
	gone    bool
}

func (e *eventWriter) send(data []byte) {
	if e.gone || e.client.Err() != nil {
		e.gone = true
		return
	}
	if !e.started {
		e.started = true
		e.w.Header().Set("Content-Type", "text/event-stream")
		e.w.Header().Set("Cache-Control", "no-cache")
		e.w.Header().Set("X-Accel-Buffering", "no")
		e.w.WriteHeader(http.StatusOK)
	}
	_ = e.control.SetWriteDeadline(time.Now().Add(30 * time.Second))
	line := make([]byte, 0, len(data)+8)
	line = append(append(append(line, "data: "...), data...), "\n\n"...)
	if _, err := e.w.Write(line); err != nil || e.control.Flush() != nil {
		e.gone = true
	}
}

// withModel makes the reply carry the public model name.
func withModel(body json.RawMessage, model string) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return body
	}
	fields["model"], _ = json.Marshal(model)
	encoded, err := json.Marshal(fields)
	if err != nil {
		return body
	}
	return encoded
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func errorBody(code, message string) []byte {
	kind := "api_error"
	if code == "insufficient_balance" || strings.HasPrefix(code, "invalid") || strings.HasSuffix(code, "not_found") {
		kind = "invalid_request_error"
	}
	body, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": kind, "code": code, "param": nil}})
	return body
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(errorBody(code, message))
}
