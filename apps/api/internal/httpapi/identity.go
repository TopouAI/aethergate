package httpapi

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/topoai/aethergate/apps/api/internal/identity"
)

type identityHandler struct {
	logger  *slog.Logger
	service *identity.Service // nil without PostgreSQL
}

func registerIdentityRoutes(mux *http.ServeMux, logger *slog.Logger, service *identity.Service) {
	h := &identityHandler{logger: logger, service: service}
	mux.HandleFunc("GET /api/v1/auth/me", h.me)
	for pattern, handler := range map[string]http.HandlerFunc{
		"POST /api/v1/auth/login":                    h.login,
		"POST /api/v1/auth/logout":                   h.logout,
		"GET /api/v1/auth/mfa":                       h.enrollment,
		"POST /api/v1/auth/mfa":                      h.verifyMFA,
		"POST /api/v1/auth/set-password":             h.setPassword,
		"POST /api/v1/auth/change-password":          h.changePassword,
		"GET /api/v1/users":                          h.list,
		"POST /api/v1/users":                         h.create,
		"POST /api/v1/users/{userID}/disable":        h.setDisabled(true),
		"POST /api/v1/users/{userID}/enable":         h.setDisabled(false),
		"POST /api/v1/users/{userID}/role":           h.setRole,
		"POST /api/v1/users/{userID}/reset-password": h.resetPassword,
		"POST /api/v1/users/{userID}/reset-mfa":      h.resetMFA,
	} {
		mux.HandleFunc(pattern, h.needsAccounts(handler))
	}
}

func (h *identityHandler) needsAccounts(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.service == nil {
			writeError(w, http.StatusServiceUnavailable, "login_not_configured", "Accounts need PostgreSQL.")
			return
		}
		handler(w, r)
	}
}

// clientIP is evidence for the log, never a basis for a decision: the header
// is believed only when a proxy on a private address sent it.
func clientIP(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	peer, err := netip.ParseAddr(host)
	if err == nil && (peer.IsLoopback() || peer.IsPrivate()) {
		parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		if forwarded, err := netip.ParseAddr(strings.TrimSpace(parts[len(parts)-1])); err == nil {
			return forwarded.String()
		}
	}
	return host
}

func (h *identityHandler) fail(w http.ResponseWriter, err error) {
	var input identity.InputError
	switch {
	case errors.As(err, &input):
		writeError(w, http.StatusUnprocessableEntity, "invalid_input", input.Error())
	case errors.Is(err, identity.ErrBadCredentials):
		writeError(w, http.StatusUnauthorized, "bad_credentials", "Wrong e-mail or password.")
	case errors.Is(err, identity.ErrBadCode):
		writeError(w, http.StatusUnauthorized, "bad_code", "Wrong or already used code.")
	case errors.Is(err, identity.ErrNoSession):
		writeError(w, http.StatusUnauthorized, "unauthorized", "Sign in again.")
	case errors.Is(err, identity.ErrTooManyAttempts):
		w.Header().Set("Retry-After", "900")
		writeError(w, http.StatusTooManyRequests, "too_many_attempts", "Too many attempts. Try again in 15 minutes.")
	case errors.Is(err, identity.ErrBadLink):
		writeError(w, http.StatusGone, "bad_link", "The link is invalid, expired or already used.")
	case errors.Is(err, identity.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden", "You do not have access to this.")
	case errors.Is(err, identity.ErrNotFound):
		writeError(w, http.StatusNotFound, "user_not_found", "The account does not exist.")
	case errors.Is(err, identity.ErrEmailTaken):
		writeError(w, http.StatusConflict, "email_taken", "This e-mail already has an account.")
	default:
		h.logger.Error("identity operation failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "login_unavailable", "Sign-in is temporarily unavailable.")
	}
}

func readBody(w http.ResponseWriter, r *http.Request, target any) bool {
	if err := decodeJSON(r, target); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "The request body must be valid JSON.")
		return false
	}
	return true
}

func setSessionCookie(w http.ResponseWriter, token string, lifetime time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", MaxAge: int(lifetime.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func writeSession(w http.ResponseWriter, session identity.Session) {
	permissions := []identity.Permission{}
	if session.Stage == identity.StageFull {
		permissions = session.Role.Permissions()
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"user": session.Principal, "stage": session.Stage, "permissions": permissions}})
}

func (h *identityHandler) me(w http.ResponseWriter, r *http.Request) {
	writeSession(w, sessionFrom(r.Context()))
}

func (h *identityHandler) login(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !readBody(w, r, &input) {
		return
	}
	token, session, err := h.service.Login(r.Context(), input.Email, input.Password, clientIP(r))
	if err != nil {
		h.fail(w, err)
		return
	}
	setSessionCookie(w, token, identity.SessionLifetime)
	writeSession(w, session)
}

func (h *identityHandler) logout(w http.ResponseWriter, r *http.Request) {
	if err := h.service.Logout(r.Context(), sessionFrom(r.Context()), clientIP(r)); err != nil {
		h.fail(w, err)
		return
	}
	setSessionCookie(w, "", -time.Second)
	w.WriteHeader(http.StatusNoContent)
}

func (h *identityHandler) enrollment(w http.ResponseWriter, r *http.Request) {
	secret, uri, err := h.service.Enrollment(r.Context(), sessionFrom(r.Context()))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]string{"secret": secret, "uri": uri}})
}

func (h *identityHandler) verifyMFA(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Code string `json:"code"`
	}
	if !readBody(w, r, &input) {
		return
	}
	token, session, err := h.service.VerifyMFA(r.Context(), sessionFrom(r.Context()), input.Code, clientIP(r))
	if err != nil {
		h.fail(w, err)
		return
	}
	setSessionCookie(w, token, identity.SessionLifetime)
	writeSession(w, session)
}

func (h *identityHandler) setPassword(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if !readBody(w, r, &input) {
		return
	}
	if err := h.service.SetPassword(r.Context(), input.Token, input.Password, clientIP(r)); err != nil {
		h.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *identityHandler) changePassword(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Current string `json:"currentPassword"`
		Next    string `json:"newPassword"`
	}
	if !readBody(w, r, &input) {
		return
	}
	err := h.service.ChangePassword(r.Context(), sessionFrom(r.Context()), input.Current, input.Next, clientIP(r))
	if errors.Is(err, identity.ErrBadCredentials) {
		// 401 would send the browser to the login page.
		writeError(w, http.StatusUnprocessableEntity, "bad_credentials", "The current password is wrong.")
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *identityHandler) list(w http.ResponseWriter, r *http.Request) {
	users, err := h.service.Users(r.Context(), principalFrom(r.Context()), r.URL.Query().Get("organizationId"))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, listPayload(users, "postgresql"))
}

func (h *identityHandler) create(w http.ResponseWriter, r *http.Request) {
	var input identity.CreateUserInput
	if !readBody(w, r, &input) {
		return
	}
	if input.WithoutLink = sessionFrom(r.Context()).Agent != nil; input.WithoutLink && !input.Role.IsCustomer() {
		writeError(w, http.StatusUnprocessableEntity, "invalid_role", "The role must be customer_admin or customer_member.")
		return
	}
	user, link, err := h.service.CreateUser(r.Context(), principalFrom(r.Context()), input, clientIP(r))
	if err != nil {
		h.fail(w, err)
		return
	}
	payload := map[string]any{"data": user}
	if !input.WithoutLink {
		payload["passwordToken"] = link
	}
	writeJSON(w, http.StatusCreated, payload)
}

func (h *identityHandler) resetPassword(w http.ResponseWriter, r *http.Request) {
	user, link, err := h.service.ResetPassword(r.Context(), principalFrom(r.Context()), r.PathValue("userID"), clientIP(r))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": user, "passwordToken": link})
}

func (h *identityHandler) setDisabled(disabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, err := h.service.SetDisabled(r.Context(), principalFrom(r.Context()), r.PathValue("userID"), disabled, clientIP(r))
		h.changed(w, user, err)
	}
}

type roleInput struct {
	Role identity.Role `json:"role"`
}

func (h *identityHandler) setRole(w http.ResponseWriter, r *http.Request) {
	var input roleInput
	if !readBody(w, r, &input) {
		return
	}
	user, err := h.service.SetRole(r.Context(), principalFrom(r.Context()), r.PathValue("userID"), input.Role, clientIP(r))
	h.changed(w, user, err)
}

func (h *identityHandler) resetMFA(w http.ResponseWriter, r *http.Request) {
	user, err := h.service.ResetMFA(r.Context(), principalFrom(r.Context()), r.PathValue("userID"), clientIP(r))
	h.changed(w, user, err)
}

func (h *identityHandler) changed(w http.ResponseWriter, user identity.User, err error) {
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": user})
}
