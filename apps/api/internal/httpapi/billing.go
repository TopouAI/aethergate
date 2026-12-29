package httpapi

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/topoai/aethergate/internal/ledger"
)

// Billing is optional. Without a store or an admin token every billing route
// refuses, because the rest of this API has no login yet and money must not be
// readable or movable by whoever can reach the port.
type Billing struct {
	Store      ledger.Store
	AdminToken string
}

const minAdminTokenLength = 24

type billingHandler struct {
	logger *slog.Logger
	Billing
}

func registerBillingRoutes(mux *http.ServeMux, logger *slog.Logger, billing Billing) {
	h := &billingHandler{logger: logger, Billing: billing}
	mux.HandleFunc("GET /api/v1/billing/accounts", h.guard(func(w http.ResponseWriter, r *http.Request) {
		data, err := h.Store.Accounts(r.Context())
		h.list(w, data, len(data), err)
	}))
	mux.HandleFunc("GET /api/v1/billing/entries", h.guard(func(w http.ResponseWriter, r *http.Request) {
		data, err := h.Store.Entries(r.Context(), r.URL.Query().Get("organizationId"), limitParam(r))
		h.list(w, data, len(data), err)
	}))
	mux.HandleFunc("GET /api/v1/billing/requests", h.guard(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		data, err := h.Store.Requests(r.Context(), query.Get("organizationId"), query.Get("status"), limitParam(r))
		h.list(w, data, len(data), err)
	}))
	mux.HandleFunc("GET /api/v1/billing/prices", h.guard(func(w http.ResponseWriter, r *http.Request) {
		data, err := h.Store.Prices(r.Context())
		h.list(w, data, len(data), err)
	}))
	mux.HandleFunc("POST /api/v1/billing/entries", h.guard(h.post))
	mux.HandleFunc("POST /api/v1/billing/prices", h.guard(h.setPrice))
	mux.HandleFunc("POST /api/v1/billing/requests/{requestID}/resolve", h.guard(h.resolve))
}

func (h *billingHandler) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.Store == nil || len(h.AdminToken) < minAdminTokenLength {
			writeError(w, http.StatusServiceUnavailable, "billing_not_configured", "Billing needs PostgreSQL and AETHERGATE_ADMIN_TOKEN.")
			return
		}
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		given, want := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(h.AdminToken))
		if !strings.EqualFold(scheme, "bearer") || subtle.ConstantTimeCompare(given[:], want[:]) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized", "A valid billing administrator token is required.")
			return
		}
		next(w, r)
	}
}

func limitParam(r *http.Request) int {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	return limit
}

func (h *billingHandler) list(w http.ResponseWriter, data any, count int, err error) {
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "meta": map[string]any{"count": count, "source": "ledger"}})
}

// decode reads the body and the operator name every money change is signed with.
func (h *billingHandler) decode(w http.ResponseWriter, r *http.Request, target any) (string, bool) {
	actor := strings.TrimSpace(r.Header.Get("X-AetherGate-Actor"))
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil || actor == "" || len(actor) > 200 {
		writeError(w, http.StatusBadRequest, "invalid_request", "Send valid JSON and name the operator in X-AetherGate-Actor.")
		return "", false
	}
	return actor, true
}

func (h *billingHandler) post(w http.ResponseWriter, r *http.Request) {
	var input struct {
		OrganizationID string  `json:"organizationId"`
		Currency       string  `json:"currency"`
		Kind           string  `json:"kind"`
		AmountMicros   int64   `json:"amountMicros"`
		RequestID      *string `json:"requestId"`
		IdempotencyKey string  `json:"idempotencyKey"`
		Note           string  `json:"note"`
	}
	actor, ok := h.decode(w, r, &input)
	if !ok {
		return
	}
	entry, err := h.Store.Post(r.Context(), ledger.PostInput{OrganizationID: input.OrganizationID, Currency: input.Currency, Kind: input.Kind,
		AmountMicros: input.AmountMicros, RequestID: input.RequestID, IdempotencyKey: input.IdempotencyKey, Note: input.Note, CreatedBy: actor})
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": entry})
}

func (h *billingHandler) setPrice(w http.ResponseWriter, r *http.Request) {
	// All three prices are required: a missing one must not silently mean free.
	var input struct {
		ModelID                     string  `json:"modelId"`
		OrganizationID              *string `json:"organizationId"`
		Currency                    string  `json:"currency"`
		InputMicrosPerMillion       *int64  `json:"inputMicrosPerMillion"`
		CachedInputMicrosPerMillion *int64  `json:"cachedInputMicrosPerMillion"`
		OutputMicrosPerMillion      *int64  `json:"outputMicrosPerMillion"`
	}
	actor, ok := h.decode(w, r, &input)
	if !ok {
		return
	}
	if input.InputMicrosPerMillion == nil || input.CachedInputMicrosPerMillion == nil || input.OutputMicrosPerMillion == nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Input, cached input and output prices are all required.")
		return
	}
	price, err := h.Store.SetPrice(r.Context(), ledger.Price{ModelID: input.ModelID, OrganizationID: input.OrganizationID, Currency: input.Currency,
		InputMicrosPerMillion: *input.InputMicrosPerMillion, CachedInputMicrosPerMillion: *input.CachedInputMicrosPerMillion,
		OutputMicrosPerMillion: *input.OutputMicrosPerMillion, CreatedBy: actor})
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": price})
}

// resolve closes a request whose usage could not be determined automatically.
func (h *billingHandler) resolve(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Action string        `json:"action"`
		Usage  *ledger.Usage `json:"usage"`
		Reason string        `json:"reason"`
	}
	actor, ok := h.decode(w, r, &input)
	if !ok {
		return
	}
	id := r.PathValue("requestID")
	var request ledger.Request
	var err error
	switch {
	case input.Action == "settle" && input.Usage != nil:
		request, err = h.Store.Settle(r.Context(), id, *input.Usage, ledger.Timing{}, actor)
	case input.Action == "release" && strings.TrimSpace(input.Reason) != "":
		request, err = h.Store.Release(r.Context(), id, "resolved by "+actor+": "+input.Reason, ledger.Timing{})
	default:
		err = ledger.ErrInvalid
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	h.logger.Info("request resolved", "request_id", id, "action", input.Action, "actor", actor)
	writeJSON(w, http.StatusOK, map[string]any{"data": request})
}

func (h *billingHandler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ledger.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "The organization, model or request does not exist.")
	case errors.Is(err, ledger.ErrInvalid):
		writeError(w, http.StatusUnprocessableEntity, "invalid_entry", "The ledger rejected these values.")
	case errors.Is(err, ledger.ErrIdempotencyConflict), errors.Is(err, ledger.ErrNotOpen):
		writeError(w, http.StatusConflict, "conflict", err.Error())
	default:
		h.logger.Error("ledger operation failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "ledger_unavailable", "The ledger is temporarily unavailable.")
	}
}
