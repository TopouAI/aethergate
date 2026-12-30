package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/topoai/aethergate/apps/api/internal/platform"
)

type apiKeyRecord = platform.APIKey

type enterpriseHandler struct {
	service  *platform.Service
	projects *platform.FoundationService // nil: the repository has no projects
	source   string
}

func registerEnterpriseRoutes(mux *http.ServeMux, logger *slog.Logger, repository platform.Repository, source string) {
	handler := &enterpriseHandler{service: platform.NewService(repository), source: source}
	if foundation, ok := repository.(platform.FoundationRepository); ok {
		handler.projects = platform.NewFoundationService(foundation)
	}
	mux.HandleFunc("GET /api/v1/organizations", handler.listOrganizations)
	mux.HandleFunc("POST /api/v1/organizations", handler.createOrganization)
	mux.HandleFunc("GET /api/v1/organizations/{organizationID}", handler.getOrganization)
	mux.HandleFunc("GET /api/v1/api-keys", handler.listAPIKeys)
	mux.HandleFunc("POST /api/v1/api-keys", handler.createAPIKey)
	mux.HandleFunc("POST /api/v1/api-keys/{apiKeyID}/revoke", handler.revokeAPIKey)
	logger.Info("enterprise routes registered", "repository", source)
}

func (h *enterpriseHandler) listOrganizations(w http.ResponseWriter, r *http.Request) {
	items, err := h.service.ListOrganizations(r.Context(), platform.OrganizationFilter{
		Query: r.URL.Query().Get("q"), Status: r.URL.Query().Get("status"),
	})
	if err != nil {
		writePlatformError(w, err, "organizations_unavailable", "Organizations could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data": items,
		"meta": map[string]any{"count": len(items), "source": h.source},
	})
}

func (h *enterpriseHandler) getOrganization(w http.ResponseWriter, r *http.Request) {
	organization, err := h.service.GetOrganization(r.Context(), r.PathValue("organizationID"))
	if err != nil {
		writePlatformError(w, err, "organization_not_found", "The organization does not exist.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": organization})
}

func (h *enterpriseHandler) createOrganization(w http.ResponseWriter, r *http.Request) {
	var input platform.CreateOrganizationInput
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "The request body must be valid JSON.")
		return
	}
	session := sessionFrom(r.Context())
	if session.Agent != nil {
		input.CreatedByAgent = session.Agent.ID
	}
	if input.Owner == "" {
		input.Owner = personBehind(session).Email
	}
	organization, err := h.service.CreateOrganization(r.Context(), input)
	if err != nil {
		writePlatformError(w, err, "organization_create_failed", notCreated(err, "organization", "contact"))
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"data": organization,
		"meta": map[string]string{"source": h.source},
	})
}

func (h *enterpriseHandler) listAPIKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := h.service.ListAPIKeys(r.Context(), platform.APIKeyFilter{
		OrganizationID: r.URL.Query().Get("organizationId"),
		Query:          r.URL.Query().Get("q"),
		Status:         r.URL.Query().Get("status"),
	})
	if err != nil {
		writePlatformError(w, err, "api_keys_unavailable", "API keys could not be loaded.")
		return
	}
	if principalFrom(r.Context()).Role.IsCustomer() {
		for index := range keys { // staff names stay internal
			keys[index].CreatedBy = ""
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data": keys,
		"meta": map[string]any{"count": len(keys), "source": h.source},
	})
}

func (h *enterpriseHandler) createAPIKey(w http.ResponseWriter, r *http.Request) {
	var input platform.CreateAPIKeyInput
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "The request body must be valid JSON.")
		return
	}
	session := sessionFrom(r.Context())
	if session.Role.IsCustomer() || input.ProjectID != nil && input.Project == "" {
		project, err := h.project(r, input)
		if err != nil {
			writePlatformError(w, err, "project_not_found", "The project does not exist.")
			return
		}
		input.Project = project.Name
	}
	// What an AI reads ends up in its conversation, so it gets no secret here.
	input.WithoutSecret = session.Agent != nil
	created, err := h.service.CreateAPIKey(r.Context(), input)
	if err != nil {
		writePlatformError(w, err, "api_key_create_failed", "The API key could not be created.")
		return
	}
	if input.WithoutSecret {
		writeJSON(w, http.StatusCreated, map[string]any{"data": created.Record, "meta": map[string]string{"source": h.source, "secretVisibility": "collect"}})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"data":   created.Record,
		"secret": created.Secret,
		"meta":   map[string]string{"source": h.source, "secretVisibility": "one-time"},
	})
}

func (h *enterpriseHandler) project(r *http.Request, input platform.CreateAPIKeyInput) (platform.Project, error) {
	if input.ProjectID == nil || h.projects == nil {
		return platform.Project{}, &platform.ValidationError{Code: "project_required", Message: "Send the projectId of the project that uses the key."}
	}
	projects, err := h.projects.ListProjects(r.Context(), input.OrganizationID, "")
	if err != nil {
		return platform.Project{}, err
	}
	index := slices.IndexFunc(projects, func(project platform.Project) bool { return project.ID == *input.ProjectID })
	if index < 0 {
		return platform.Project{}, platform.ErrNotFound
	}
	return projects[index], nil
}

func (h *enterpriseHandler) revokeAPIKey(w http.ResponseWriter, r *http.Request) {
	id, caller := r.PathValue("apiKeyID"), principalFrom(r.Context())
	if caller.Role.IsCustomer() { // only their own keys
		keys, err := h.service.ListAPIKeys(r.Context(), platform.APIKeyFilter{ID: id, OrganizationID: caller.OrganizationID})
		if err == nil && len(keys) == 0 {
			err = platform.ErrNotFound
		}
		if err != nil {
			writePlatformError(w, err, "api_key_revoke_failed", "The API key could not be revoked.")
			return
		}
	}
	key, err := h.service.RevokeAPIKey(r.Context(), id, r.Header.Get(actorHeader))
	if err != nil {
		writePlatformError(w, err, "api_key_revoke_failed", "The API key could not be revoked.")
		return
	}
	if caller.Role.IsCustomer() {
		key.CreatedBy = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": key})
}

// notCreated names the cause when the caller can fix it.
func notCreated(err error, kind, parent string) string {
	switch {
	case errors.Is(err, platform.ErrConflict):
		return "This name or slug already belongs to another " + kind + "."
	case errors.Is(err, platform.ErrNotFound):
		return "The " + parent + " does not exist."
	}
	return "The " + kind + " could not be created."
}

func writePlatformError(w http.ResponseWriter, err error, fallbackCode, fallbackMessage string) {
	var validation *platform.ValidationError
	switch {
	case errors.As(err, &validation):
		writeError(w, http.StatusUnprocessableEntity, validation.Code, validation.Message)
	case errors.Is(err, platform.ErrNotFound):
		writeError(w, http.StatusNotFound, fallbackCode, fallbackMessage)
	case errors.Is(err, platform.ErrConflict):
		writeError(w, http.StatusConflict, fallbackCode, fallbackMessage)
	case errors.Is(err, platform.ErrInactive):
		writeError(w, http.StatusConflict, "api_key_not_active", "Only an active API key can be revoked.")
	default:
		writeError(w, http.StatusInternalServerError, fallbackCode, fallbackMessage)
	}
}
