package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/topoai/aethergate/apps/api/internal/identity"
)

// rule says who may call a route. Every route needs one: a route that is
// missing here is refused, so a new handler cannot be exposed by accident.
type rule struct {
	level      level
	permission identity.Permission
	// signed lists the JSON body fields that name the person acting. They are
	// overwritten with the signed-in person.
	signed []string
}

type level int

const (
	levelPermission level = iota // a full session with rule.permission
	levelPublic
	levelPartial // also a session that still has to pass the second factor
	levelAnyUser // any full session
)

func needs(permission identity.Permission, signed ...string) rule {
	return rule{permission: permission, signed: signed}
}

var rules = map[string]rule{
	"GET /healthz": {level: levelPublic},
	"GET /readyz":  {level: levelPublic},

	"POST /api/v1/auth/login":           {level: levelPublic},
	"POST /api/v1/auth/set-password":    {level: levelPublic},
	"GET /api/v1/auth/me":               {level: levelPartial},
	"POST /api/v1/auth/logout":          {level: levelPartial},
	"GET /api/v1/auth/mfa":              {level: levelPartial},
	"POST /api/v1/auth/mfa":             {level: levelPartial},
	"POST /api/v1/auth/change-password": {level: levelAnyUser},

	// Customers can reach only the routes in this block. Each one is limited to
	// their own organization by gate.protect or by the identity service.
	"GET /api/v1/users":                          needs(identity.UsersManage),
	"POST /api/v1/users":                         needs(identity.UsersManage),
	"POST /api/v1/users/{userID}/disable":        needs(identity.UsersManage),
	"POST /api/v1/users/{userID}/enable":         needs(identity.UsersManage),
	"POST /api/v1/users/{userID}/role":           needs(identity.UsersManage),
	"POST /api/v1/users/{userID}/reset-password": needs(identity.UsersManage),
	"POST /api/v1/users/{userID}/reset-mfa":      needs(identity.UsersManage),
	"GET /api/v1/api-keys":                       needs(identity.KeysRead),
	"GET /api/v1/billing/requests":               needs(identity.UsageRead),
	"GET /api/v1/billing/prices":                 needs(identity.UsageRead),
	"GET /api/v1/billing/accounts":               needs(identity.BillingRead),
	"GET /api/v1/billing/entries":                needs(identity.BillingRead),

	"POST /api/v1/billing/entries":                      needs(identity.BillingWrite),
	"POST /api/v1/billing/prices":                       needs(identity.BillingWrite),
	"POST /api/v1/billing/requests/{requestID}/resolve": needs(identity.BillingWrite),

	"GET /api/v1/organizations":                  needs(identity.OrganizationsRead),
	"GET /api/v1/organizations/{organizationID}": needs(identity.OrganizationsRead),
	"POST /api/v1/organizations":                 needs(identity.PlatformManage),
	"POST /api/v1/api-keys":                      needs(identity.PlatformManage, "createdBy"),
	"POST /api/v1/api-keys/{apiKeyID}/revoke":    needs(identity.PlatformManage),

	"GET /api/v1/overview":                                              needs(identity.PlatformManage),
	"GET /api/v1/requests":                                              needs(identity.PlatformManage),
	"GET /api/v1/requests/{requestID}":                                  needs(identity.PlatformManage),
	"GET /api/v1/workspaces":                                            needs(identity.PlatformManage),
	"POST /api/v1/workspaces":                                           needs(identity.PlatformManage),
	"GET /api/v1/projects":                                              needs(identity.PlatformManage),
	"POST /api/v1/projects":                                             needs(identity.PlatformManage),
	"GET /api/v1/models":                                                needs(identity.PlatformManage),
	"POST /api/v1/models":                                               needs(identity.PlatformManage),
	"GET /api/v1/modeldock":                                             needs(identity.PlatformManage),
	"PUT /api/v1/modeldock":                                             needs(identity.PlatformManage),
	"POST /api/v1/modeldock/test":                                       needs(identity.PlatformManage),
	"POST /api/v1/modeldock/enable":                                     needs(identity.PlatformManage),
	"POST /api/v1/modeldock/disable":                                    needs(identity.PlatformManage),
	"GET /api/v1/modeldock/offers":                                      needs(identity.PlatformManage),
	"PUT /api/v1/modeldock/models":                                      needs(identity.PlatformManage),
	"POST /api/v1/modeldock/models/test":                                needs(identity.PlatformManage),
	"POST /api/v1/modeldock/models/remove":                              needs(identity.PlatformManage),
	"GET /api/v1/providers":                                             needs(identity.PlatformManage),
	"POST /api/v1/providers":                                            needs(identity.PlatformManage),
	"GET /api/v1/provider-health-events":                                needs(identity.PlatformManage),
	"GET /api/v1/provider-health-probes":                                needs(identity.PlatformManage),
	"POST /api/v1/providers/{providerID}/health/probes":                 needs(identity.PlatformManage, "requestedBy"),
	"POST /api/v1/providers/{providerID}/health/observations":           needs(identity.PlatformManage),
	"POST /api/v1/providers/{providerID}/maintenance":                   needs(identity.PlatformManage),
	"GET /api/v1/routing-policies":                                      needs(identity.PlatformManage),
	"POST /api/v1/routing-policies":                                     needs(identity.PlatformManage),
	"POST /api/v1/routing-policies/{policyID}/activate":                 needs(identity.PlatformManage),
	"POST /api/v1/routing-policies/{policyID}/pause":                    needs(identity.PlatformManage),
	"GET /api/v1/rate-limits":                                           needs(identity.PlatformManage),
	"POST /api/v1/rate-limits":                                          needs(identity.PlatformManage),
	"POST /api/v1/rate-limits/evaluate":                                 needs(identity.PlatformManage),
	"POST /api/v1/rate-limits/{ruleID}/enforce":                         needs(identity.PlatformManage),
	"POST /api/v1/rate-limits/{ruleID}/disable":                         needs(identity.PlatformManage),
	"GET /api/v1/budgets":                                               needs(identity.PlatformManage),
	"POST /api/v1/budgets":                                              needs(identity.PlatformManage),
	"POST /api/v1/budgets/evaluate":                                     needs(identity.PlatformManage),
	"POST /api/v1/budgets/{budgetID}/activate":                          needs(identity.PlatformManage),
	"POST /api/v1/budgets/{budgetID}/pause":                             needs(identity.PlatformManage),
	"GET /api/v1/alerts":                                                needs(identity.PlatformManage),
	"POST /api/v1/alerts":                                               needs(identity.PlatformManage),
	"GET /api/v1/alert-incidents":                                       needs(identity.PlatformManage),
	"POST /api/v1/alerts/evaluate":                                      needs(identity.PlatformManage),
	"POST /api/v1/alerts/{alertID}/enable":                              needs(identity.PlatformManage),
	"POST /api/v1/alerts/{alertID}/disable":                             needs(identity.PlatformManage),
	"GET /api/v1/webhooks":                                              needs(identity.PlatformManage),
	"POST /api/v1/webhooks":                                             needs(identity.PlatformManage),
	"POST /api/v1/webhooks/{webhookID}/enable":                          needs(identity.PlatformManage),
	"POST /api/v1/webhooks/{webhookID}/disable":                         needs(identity.PlatformManage),
	"POST /api/v1/webhooks/{webhookID}/test":                            needs(identity.PlatformManage),
	"GET /api/v1/webhook-deliveries":                                    needs(identity.PlatformManage),
	"POST /api/v1/webhook-deliveries/{deliveryID}/retry":                needs(identity.PlatformManage),
	"POST /api/v1/webhook-deliveries/{deliveryID}/replay":               needs(identity.PlatformManage),
	"GET /api/v1/reports":                                               needs(identity.PlatformManage),
	"POST /api/v1/reports":                                              needs(identity.PlatformManage),
	"POST /api/v1/reports/{reportID}/activate":                          needs(identity.PlatformManage),
	"POST /api/v1/reports/{reportID}/pause":                             needs(identity.PlatformManage),
	"POST /api/v1/reports/{reportID}/run":                               needs(identity.PlatformManage, "requestedBy"),
	"GET /api/v1/report-runs":                                           needs(identity.PlatformManage),
	"POST /api/v1/report-runs/{runID}/retry":                            needs(identity.PlatformManage, "requestedBy"),
	"GET /api/v1/notifications":                                         needs(identity.PlatformManage),
	"POST /api/v1/notifications":                                        needs(identity.PlatformManage),
	"POST /api/v1/notifications/read-all":                               needs(identity.PlatformManage),
	"POST /api/v1/notifications/{notificationID}/read":                  needs(identity.PlatformManage),
	"POST /api/v1/notifications/{notificationID}/unread":                needs(identity.PlatformManage),
	"POST /api/v1/notifications/{notificationID}/archive":               needs(identity.PlatformManage),
	"GET /api/v1/notification-preferences":                              needs(identity.PlatformManage),
	"PUT /api/v1/notification-preferences":                              needs(identity.PlatformManage),
	"GET /api/v1/notification-escalation-policies":                      needs(identity.PlatformManage),
	"POST /api/v1/notification-escalation-policies":                     needs(identity.PlatformManage),
	"POST /api/v1/notification-escalation-policies/evaluate":            needs(identity.PlatformManage),
	"POST /api/v1/notification-escalation-policies/{policyID}/activate": needs(identity.PlatformManage),
	"POST /api/v1/notification-escalation-policies/{policyID}/pause":    needs(identity.PlatformManage),
	"GET /api/v1/notification-deliveries":                               needs(identity.PlatformManage),
	"POST /api/v1/notification-deliveries/{deliveryID}/retry":           needs(identity.PlatformManage),
	"GET /api/v1/audit-events":                                          needs(identity.PlatformManage),
	"POST /api/v1/audit-events":                                         needs(identity.PlatformManage, "actorId", "actorEmail"),
	"GET /api/v1/audit-events/verify":                                   needs(identity.PlatformManage),
	"GET /api/v1/audit-retention":                                       needs(identity.PlatformManage),
	"PUT /api/v1/audit-retention":                                       needs(identity.PlatformManage, "updatedBy"),
	"GET /api/v1/audit-exports":                                         needs(identity.PlatformManage),
	"POST /api/v1/audit-exports":                                        needs(identity.PlatformManage, "requestedBy"),
	"POST /api/v1/audit-exports/{exportID}/retry":                       needs(identity.PlatformManage, "requestedBy"),
	"GET /api/v1/vault/secrets":                                         needs(identity.PlatformManage),
	"POST /api/v1/vault/secrets":                                        needs(identity.PlatformManage, "createdBy"),
	"GET /api/v1/vault/secrets/{secretID}":                              needs(identity.PlatformManage),
	"POST /api/v1/vault/secrets/{secretID}/rotate":                      needs(identity.PlatformManage, "rotatedBy"),
	"POST /api/v1/vault/secrets/{secretID}/disable":                     needs(identity.PlatformManage, "disabledBy"),
	"GET /api/v1/vault/access-events":                                   needs(identity.PlatformManage),
	"GET /api/v1/integrations/litellm/status":                           needs(identity.PlatformManage),
	"POST /api/v1/integrations/litellm/verify":                          needs(identity.PlatformManage),
}

const (
	// The prefix makes browsers insist on HTTPS (localhost excepted), the whole
	// path and no Domain attribute.
	sessionCookie         = "__Host-aethergate_session"
	actorHeader           = "X-AetherGate-Actor"
	minServiceTokenLength = 24
	maxBodyBytes          = 1 << 20
)

type sessionSource interface {
	Session(ctx context.Context, token string) (identity.Session, error)
}

// gate decides about every request before a handler sees it.
type gate struct {
	logger       *slog.Logger
	sessions     sessionSource // nil: nobody can sign in
	serviceToken string
	open         bool
}

type sessionKey struct{}

func sessionFrom(ctx context.Context) identity.Session {
	session, _ := ctx.Value(sessionKey{}).(identity.Session)
	return session
}

func principalFrom(ctx context.Context) identity.Principal { return sessionFrom(ctx).Principal }

func (g *gate) protect(mux *http.ServeMux) http.Handler {
	guarded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		_, pattern := mux.Handler(r)
		if pattern == "" { // 404 or 405
			mux.ServeHTTP(w, r)
			return
		}
		rule, known := rules[pattern]
		if !known {
			g.logger.Error("route has no access rule", "pattern", pattern)
			writeError(w, http.StatusForbidden, "forbidden", "You do not have access to this.")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		if rule.level == levelPublic {
			mux.ServeHTTP(w, r)
			return
		}
		session, err := g.authenticate(r)
		switch {
		case errors.Is(err, identity.ErrNoSession):
			writeError(w, http.StatusUnauthorized, "unauthorized", "Sign in first.")
			return
		case errors.Is(err, errNoActor):
			writeError(w, http.StatusBadRequest, "actor_required", "Name the operator in "+actorHeader+".")
			return
		case err != nil:
			g.logger.Error("session check failed", "error", err)
			writeError(w, http.StatusServiceUnavailable, "login_unavailable", "Sign-in is temporarily unavailable.")
			return
		}
		if session.Stage != identity.StageFull && rule.level != levelPartial {
			writeError(w, http.StatusUnauthorized, "mfa_required", "Finish signing in with your authenticator app.")
			return
		}
		if rule.level == levelPermission && !session.Can(rule.permission) {
			writeError(w, http.StatusForbidden, "forbidden", "You do not have access to this.")
			return
		}
		if session.Role.IsCustomer() {
			// The organization comes from the account, never from the caller.
			query := r.URL.Query()
			if asked, given := query["organizationId"]; given && (len(asked) != 1 || asked[0] != session.OrganizationID) {
				writeError(w, http.StatusForbidden, "forbidden", "You do not have access to this.")
				return
			}
			query.Set("organizationId", session.OrganizationID)
			r.URL.RawQuery = query.Encode()
		}
		r.Header.Set(actorHeader, session.Email)
		if len(rule.signed) > 0 {
			if err := signBody(r, rule.signed, session.Principal); err != nil {
				writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "The request body is too large.")
				return
			}
		}
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, session)))
	})
	// Refuses writes that another website makes with this browser's cookie.
	protection := http.NewCrossOriginProtection()
	protection.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusForbidden, "cross_origin", "Cross-origin requests are not allowed.")
	}))
	return protection.Handler(guarded)
}

var errNoActor = errors.New("the service token needs a named operator")

func (g *gate) authenticate(r *http.Request) (identity.Session, error) {
	if g.open {
		return identity.Session{Stage: identity.StageFull, Principal: identity.Principal{
			UserID: "development", Email: "developer@localhost", DisplayName: "Local preview", Role: identity.PlatformAdmin}}, nil
	}
	// Scripts use the service token; it never comes from a browser.
	if header := r.Header.Get("Authorization"); header != "" {
		scheme, token, _ := strings.Cut(header, " ")
		given, want := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(g.serviceToken))
		if len(g.serviceToken) < minServiceTokenLength || !strings.EqualFold(scheme, "bearer") || subtle.ConstantTimeCompare(given[:], want[:]) != 1 {
			return identity.Session{}, identity.ErrNoSession
		}
		actor := strings.TrimSpace(r.Header.Get(actorHeader))
		if len(actor) > 200 || (actor == "" && r.Method != http.MethodGet) {
			return identity.Session{}, errNoActor
		}
		return identity.Session{Stage: identity.StageFull, Principal: identity.Principal{
			UserID: "service", Email: actor, DisplayName: "Service token", Role: identity.PlatformAdmin}}, nil
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || g.sessions == nil {
		return identity.Session{}, identity.ErrNoSession
	}
	return g.sessions.Session(r.Context(), cookie.Value)
}

// signBody replaces the fields that name the acting person. A body that is not
// a JSON object passes through unchanged, and the handler rejects it.
func signBody(r *http.Request, fields []string, principal identity.Principal) error {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	var values map[string]json.RawMessage
	if len(bytes.TrimSpace(body)) == 0 {
		values = map[string]json.RawMessage{}
	} else if json.Unmarshal(body, &values) != nil || values == nil {
		r.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	for _, field := range fields {
		// Go matches JSON names without case, so remove every spelling first.
		for name := range values {
			if strings.EqualFold(name, field) {
				delete(values, name)
			}
		}
		name := principal.Email
		if field == "actorId" {
			name = principal.UserID
		}
		values[field], _ = json.Marshal(name)
	}
	signed, err := json.Marshal(values)
	if err != nil {
		return err
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(signed)), int64(len(signed))
	return nil
}
