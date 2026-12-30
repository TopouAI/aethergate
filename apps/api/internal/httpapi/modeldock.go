package httpapi

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/topoai/aethergate/apps/api/internal/modeldock"
)

type modelDockHandler struct {
	logger  *slog.Logger
	service *modeldock.Service // nil without PostgreSQL
}

// Model names can contain slashes, so they travel in the body.
func registerModelDockRoutes(mux *http.ServeMux, logger *slog.Logger, service *modeldock.Service) {
	h := &modelDockHandler{logger: logger, service: service}
	for pattern, handler := range map[string]http.HandlerFunc{
		"GET /api/v1/modeldock":                h.get,
		"PUT /api/v1/modeldock":                h.save,
		"POST /api/v1/modeldock/test":          h.test,
		"POST /api/v1/modeldock/enable":        h.setEnabled(true),
		"POST /api/v1/modeldock/disable":       h.setEnabled(false),
		"GET /api/v1/modeldock/offers":         h.offers,
		"PUT /api/v1/modeldock/models":         h.setModel,
		"POST /api/v1/modeldock/models/test":   h.testModel,
		"POST /api/v1/modeldock/models/remove": h.removeModel,
	} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if h.service == nil {
				writeError(w, http.StatusServiceUnavailable, "modeldock_not_configured", "ModelDock needs PostgreSQL.")
				return
			}
			handler(w, r)
		})
	}
}

func (h *modelDockHandler) answer(w http.ResponseWriter, data any, err error) {
	var input modeldock.InputError
	var problem modeldock.Problem
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"data": data})
	case errors.As(err, &input):
		writeError(w, http.StatusUnprocessableEntity, "invalid_input", input.Error())
	case errors.As(err, &problem):
		writeError(w, http.StatusUnprocessableEntity, "modeldock_"+string(problem), problem.Error())
	case errors.Is(err, modeldock.ErrNotConnected):
		writeError(w, http.StatusConflict, "modeldock_not_connected", "Connect ModelDock first.")
	case errors.Is(err, modeldock.ErrOwnEngine):
		writeError(w, http.StatusConflict, "model_on_own_engine", "A model with this name is already in the list and does not run on ModelDock. Confirm that its requests shall go there from now on.")
	case errors.Is(err, modeldock.ErrNotFound):
		writeError(w, http.StatusNotFound, "model_not_found", "No ModelDock model with this name is for sale.")
	default:
		h.logger.Error("ModelDock operation failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "modeldock_unavailable", "The ModelDock settings are temporarily unavailable.")
	}
}

func (h *modelDockHandler) get(w http.ResponseWriter, r *http.Request) {
	models, err := h.service.Models(r.Context())
	if err != nil {
		h.answer(w, nil, err)
		return
	}
	connection, err := h.service.Connection(r.Context())
	if errors.Is(err, modeldock.ErrNotConnected) {
		h.answer(w, map[string]any{"connection": nil, "models": models}, nil)
		return
	}
	h.answer(w, map[string]any{"connection": connection, "models": models}, err)
}

func (h *modelDockHandler) save(w http.ResponseWriter, r *http.Request) {
	var input struct {
		BaseURL string `json:"baseUrl"`
		Key     string `json:"key"`
	}
	if !readBody(w, r, &input) {
		return
	}
	connection, err := h.service.Save(r.Context(), input.BaseURL, input.Key, principalFrom(r.Context()).Email)
	h.answer(w, connection, err)
}

func (h *modelDockHandler) test(w http.ResponseWriter, r *http.Request) {
	connection, err := h.service.Test(r.Context())
	h.answer(w, connection, err)
}

func (h *modelDockHandler) setEnabled(enabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		connection, err := h.service.SetEnabled(r.Context(), enabled, principalFrom(r.Context()).Email)
		h.answer(w, connection, err)
	}
}

func (h *modelDockHandler) offers(w http.ResponseWriter, r *http.Request) {
	offers, err := h.service.Offered(r.Context())
	h.answer(w, offers, err)
}

func (h *modelDockHandler) setModel(w http.ResponseWriter, r *http.Request) {
	var input struct {
		modeldock.Model
		Move bool `json:"move"`
	}
	if !readBody(w, r, &input) {
		return
	}
	model, err := h.service.SetModel(r.Context(), input.Model, input.Move, principalFrom(r.Context()).Email)
	h.answer(w, model, err)
}

type modelDockID struct {
	ID string `json:"id"`
}

func (h *modelDockHandler) testModel(w http.ResponseWriter, r *http.Request) {
	var input modelDockID
	if !readBody(w, r, &input) {
		return
	}
	result, err := h.service.TestModel(r.Context(), input.ID)
	h.answer(w, result, err)
}

func (h *modelDockHandler) removeModel(w http.ResponseWriter, r *http.Request) {
	var input modelDockID
	if !readBody(w, r, &input) {
		return
	}
	h.answer(w, input, h.service.RemoveModel(r.Context(), input.ID, principalFrom(r.Context()).Email))
}
