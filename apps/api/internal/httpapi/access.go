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
	// signed lists the JSON body fields that the session decides: who acts, and
	// for customers and AI tools also "organizationId". See signBody.
	signed []string
	// personOnly refuses the service token. AI tools are refused anyway.
	personOnly bool
}

type level int

const (
	levelPermission level = iota // a full session with rule.permission
	levelPublic
	levelPartial // also a session that still has to pass the second factor
	levelAnyUser // any full session
	levelAgent   // only an AI tool, about itself
)

func needs(permission identity.Permission, signed ...string) rule {
	return rule{permission: permission, signed: signed}
}

func byPerson(permission identity.Permission) rule {
	return rule{permission: permission, personOnly: true}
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
	"POST /api/v1/users":                         needs(identity.UsersManage, "organizationId"),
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
	"POST /api/v1/api-keys":                      needs(identity.KeysManage, "createdBy", "organizationId"),
	"POST /api/v1/api-keys/{apiKeyID}/revoke":    needs(identity.KeysManage),
	"POST /api/v1/api-keys/{apiKeyID}/secret":    needs(identity.KeysManage),
	"GET /api/v1/models":                         needs(identity.KeysManage),
	"GET /api/v1/workspaces":                     needs(identity.ProjectsManage),
	"POST /api/v1/workspaces":                    needs(identity.ProjectsManage, "organizationId"),
	"GET /api/v1/projects":                       needs(identity.ProjectsManage),
	"POST /api/v1/projects":                      needs(identity.ProjectsManage, "organizationId"),

	// AI tools. What they may call beyond this block is in operations.go.
	"POST /api/v1/agent/logins":                       {level: levelPublic},
	"GET /api/v1/agent":                               {level: levelAgent},
	"GET /api/v1/agent/operations":                    {level: levelAgent},
	"GET /api/v1/agent/requests":                      {level: levelAgent},
	"POST /api/v1/agent/logout":                       {level: levelAgent},
	"GET /api/v1/agents":                              needs(identity.AgentsManage),
	"POST /api/v1/agents":                             byPerson(identity.AgentsManage),
	"POST /api/v1/agents/lookup":                      byPerson(identity.AgentsManage),
	"POST /api/v1/agents/{agentID}/revoke":            needs(identity.AgentsManage),
	"GET /api/v1/agent-activity":                      needs(identity.AgentsManage),
	"GET /api/v1/agent-requests":                      needs(identity.AgentsApprove),
	"POST /api/v1/agent-requests/{requestID}/approve": byPerson(identity.AgentsApprove),
	"POST /api/v1/agent-requests/{requestID}/reject":  byPerson(identity.AgentsApprove),

	"POST /api/v1/billing/entries":                      needs(identity.BillingWrite, "organizationId"),
	"POST /api/v1/billing/prices":                       needs(identity.BillingWrite, "organizationId"),
	"POST /api/v1/billing/requests/{requestID}/resolve": needs(identity.BillingWrite),

	"GET /api/v1/organizations":                  needs(identity.OrganizationsRead),
	"GET /api/v1/organizations/{organizationID}": needs(identity.OrganizationsRead),
	"POST /api/v1/organizations":                 needs(identity.PlatformManage),

	"GET /api/v1/overview":                                              needs(identity.PlatformManage),
	"GET /api/v1/requests":                                              needs(identity.PlatformManage),
	"GET /api/v1/requests/{requestID}":                                  needs(identity.PlatformManage),
	"POST /api/v1/models":                                               needs(identity.PlatformManage),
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
	serviceUserID         = "service"
	minServiceTokenLength = 24
	maxBodyBytes          = 1 << 20
	maxAgentBodyBytes     = 32 << 10 // must fit into an audit event and an approval page
)

type sessionSource interface {
	Session(ctx context.Context, token string) (identity.Session, error)
	AgentSession(ctx context.Context, token string) (identity.Session, error)
}

// gate decides about every request before a handler sees it.
type gate struct {
	logger       *slog.Logger
	sessions     sessionSource // nil: nobody can sign in
	serviceToken string
	open         bool

	mux    *http.ServeMux
	agents *agentHandler
}

type sessionKey struct{}

func sessionFrom(ctx context.Context) identity.Session {
	session, _ := ctx.Value(sessionKey{}).(identity.Session)
	return session
}

func principalFrom(ctx context.Context) identity.Principal { return sessionFrom(ctx).Principal }

// personBehind is who answers for a request: the caller, or whoever connected
// the AI that calls.
func personBehind(session identity.Session) identity.Principal {
	if session.Agent != nil {
		return session.Agent.Owner()
	}
	return session.Principal
}

func (g *gate) protect() http.Handler {
	guarded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		_, pattern := g.mux.Handler(r)
		if pattern == "" { // 404 or 405
			g.mux.ServeHTTP(w, r)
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
			g.mux.ServeHTTP(w, r)
			return
		}
		session, err := g.authenticate(r)
		switch {
		case errors.Is(err, identity.ErrAgentWaiting):
			writeError(w, http.StatusUnauthorized, "approval_pending", "Nobody has approved this login yet.")
			return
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
		if session.Agent != nil && rule.level != levelAgent {
			g.serveAgent(w, r, pattern, session)
			return
		}
		g.servePerson(w, r, pattern, session)
	})
	// Refuses writes that another website makes with this browser's cookie.
	protection := http.NewCrossOriginProtection()
	protection.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusForbidden, "cross_origin", "Cross-origin requests are not allowed.")
	}))
	return protection.Handler(guarded)
}

// servePerson applies the rule of a route to a signed-in person. A request of
// an AI that somebody approved comes through here too, as that person.
func (g *gate) servePerson(w http.ResponseWriter, r *http.Request, pattern string, session identity.Session) {
	rule := rules[pattern]
	switch {
	case session.Stage != identity.StageFull && rule.level != levelPartial:
		writeError(w, http.StatusUnauthorized, "mfa_required", "Finish signing in with your authenticator app.")
	case rule.level == levelPermission && !session.Can(rule.permission), rule.level == levelAgent && session.Agent == nil:
		writeError(w, http.StatusForbidden, "forbidden", "You do not have access to this.")
	case rule.personOnly && session.UserID == serviceUserID:
		writeError(w, http.StatusForbidden, "person_required", "A signed-in person has to do this in the Console.")
	default:
		g.forward(w, r, g.mux, rule, session)
	}
}

// serveAgent lets an AI reach only what operations.go lists, and only as far
// as the person who connected it may go.
func (g *gate) serveAgent(w http.ResponseWriter, r *http.Request, pattern string, session identity.Session) {
	operation, listed := operations[pattern]
	rule, agent := rules[pattern], session.Agent
	switch {
	case !listed || operation.Secret && !agent.OwnerRole.IsCustomer():
		g.logger.Warn("AI tool refused", "agent", agent.ID, "route", pattern)
		writeError(w, http.StatusForbidden, "person_required", "AI tools cannot do this. Ask a person to do it in the Console.")
		return
	case !agent.Owner().Can(rule.permission):
		g.logger.Warn("AI tool refused", "agent", agent.ID, "route", pattern)
		writeError(w, http.StatusForbidden, "forbidden", "The person who connected this AI may not do this, so the AI may not either.")
		return
	case operation.scope == scopeNew && agent.OrganizationID != "":
		writeError(w, http.StatusConflict, "company_exists", "This login already belongs to "+agent.OrganizationName+". Log in again to import another company.")
		return
	case operation.scope == scopeOrganization && agent.OrganizationID == "":
		writeError(w, http.StatusConflict, "company_missing", "Create the company first.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAgentBodyBytes)
	var next http.Handler = g.mux
	if operation.Approval {
		next = g.agents.submissions
	}
	if r.Method != http.MethodGet {
		next = g.agents.recorded(operation, next)
	}
	g.forward(w, r, next, rule, session)
}

// forward fixes the organization and the names in a request before a handler
// sees it.
func (g *gate) forward(w http.ResponseWriter, r *http.Request, next http.Handler, rule rule, session identity.Session) {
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
		switch err := signBody(r, rule.signed, session.Principal); {
		case errors.Is(err, errOtherOrganization):
			writeError(w, http.StatusForbidden, "forbidden", "You do not have access to this.")
			return
		case errors.Is(err, errInvalidBody):
			writeError(w, errInvalidBody.status, errInvalidBody.code, errInvalidBody.message)
			return
		case err != nil:
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "The request body is too large.")
			return
		}
	}
	next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, session)))
}

var (
	errNoActor           = errors.New("the service token needs a named operator")
	errOtherOrganization = errors.New("the body names another organization")
)

func (g *gate) authenticate(r *http.Request) (identity.Session, error) {
	if g.open {
		return identity.Session{Stage: identity.StageFull, Principal: identity.Principal{
			UserID: "development", Email: "developer@localhost", DisplayName: "Local preview", Role: identity.PlatformAdmin}}, nil
	}
	// Scripts use the service token and AI tools their own; neither comes from a browser.
	if header := r.Header.Get("Authorization"); header != "" {
		scheme, token, _ := strings.Cut(header, " ")
		if strings.HasPrefix(token, identity.AgentTokenPrefix) {
			if g.sessions == nil || !strings.EqualFold(scheme, "bearer") {
				return identity.Session{}, identity.ErrNoSession
			}
			return g.sessions.AgentSession(r.Context(), token)
		}
		given, want := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(g.serviceToken))
		if len(g.serviceToken) < minServiceTokenLength || !strings.EqualFold(scheme, "bearer") || subtle.ConstantTimeCompare(given[:], want[:]) != 1 {
			return identity.Session{}, identity.ErrNoSession
		}
		actor := strings.TrimSpace(r.Header.Get(actorHeader))
		if len(actor) > 200 || (actor == "" && r.Method != http.MethodGet) {
			return identity.Session{}, errNoActor
		}
		return identity.Session{Stage: identity.StageFull, Principal: identity.Principal{
			UserID: serviceUserID, Email: actor, DisplayName: "Service token", Role: identity.PlatformAdmin}}, nil
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || g.sessions == nil {
		return identity.Session{}, identity.ErrNoSession
	}
	return g.sessions.Session(r.Context(), cookie.Value)
}

// signBody replaces the fields that the session decides. For customers and AI
// tools "organizationId" is their own organization, and naming another one is an
// error; staff choose it themselves. A body that is not one JSON object is
// refused here: a handler must never see a body that this could not check.
func signBody(r *http.Request, fields []string, principal identity.Principal) error {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	var values map[string]json.RawMessage
	if len(bytes.TrimSpace(body)) == 0 {
		values = map[string]json.RawMessage{}
	} else if json.Unmarshal(body, &values) != nil || values == nil {
		return errInvalidBody
	}
	for _, field := range fields {
		value := principal.Email
		switch field {
		case "actorId":
			value = principal.UserID
		case "organizationId":
			if !principal.Role.IsCustomer() {
				continue
			}
			value = principal.OrganizationID
		}
		// Go matches JSON names without case, so remove every spelling first.
		for name, given := range values {
			if !strings.EqualFold(name, field) {
				continue
			}
			var asked string
			if field == "organizationId" && (json.Unmarshal(given, &asked) != nil || asked != "" && asked != value) {
				return errOtherOrganization
			}
			delete(values, name)
		}
		values[field], _ = json.Marshal(value)
	}
	signed, err := json.Marshal(values)
	if err != nil {
		return err
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(signed)), int64(len(signed))
	return nil
}
