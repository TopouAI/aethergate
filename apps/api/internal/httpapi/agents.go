package httpapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/topoai/aethergate/apps/api/internal/identity"
	"github.com/topoai/aethergate/apps/api/internal/platform"
	"github.com/topoai/aethergate/internal/ledger"
)

// reasonHeader carries, percent-encoded, why an AI wants something. The person
// who decides reads it next to what the request really does.
const reasonHeader = "X-AetherGate-Reason"

const maxQuoted = 200 // characters

// agentHandler connects AI tools and runs what people approve.
type agentHandler struct {
	identityHandler
	gate     *gate
	platform *platform.Service
	audit    *platform.AuditService // nil: the repository keeps no audit events
	ledger   ledger.Store
	edgeURL  string
	// submissions receives the calls that need an approval, on the same paths.
	submissions *http.ServeMux
}

func registerAgentRoutes(mux *http.ServeMux, logger *slog.Logger, options Options, gate *gate) *agentHandler {
	h := &agentHandler{identityHandler: identityHandler{logger: logger, service: options.Identity}, gate: gate,
		platform: platform.NewService(options.Repository), ledger: options.Ledger, edgeURL: strings.TrimRight(options.EdgeURL, "/"), submissions: http.NewServeMux()}
	if repository, ok := options.Repository.(platform.AuditRepository); ok {
		h.audit = platform.NewAuditService(repository)
	}
	for pattern, handler := range map[string]http.HandlerFunc{
		"POST /api/v1/agent/logins":                       h.startLogin,
		"GET /api/v1/agent":                               h.whoami,
		"GET /api/v1/agent/operations":                    h.operations,
		"GET /api/v1/agent/requests":                      h.ownRequests,
		"POST /api/v1/agent/logout":                       h.logoutAgent,
		"GET /api/v1/agents":                              h.list,
		"POST /api/v1/agents":                             h.connect,
		"POST /api/v1/agents/lookup":                      h.lookup,
		"POST /api/v1/agents/{agentID}/revoke":            h.revoke,
		"GET /api/v1/agent-activity":                      h.activity,
		"GET /api/v1/agent-requests":                      h.requests,
		"POST /api/v1/agent-requests/{requestID}/approve": h.approve,
		"POST /api/v1/agent-requests/{requestID}/reject":  h.reject,
		"POST /api/v1/api-keys/{apiKeyID}/secret":         h.collect,
	} {
		mux.HandleFunc(pattern, h.needsAccounts(handler))
	}
	for pattern, operation := range operations {
		if operation.Approval {
			h.submissions.HandleFunc(pattern, h.needsAccounts(h.submit(operation)))
		}
	}
	return h
}

// refusal is an error with its own answer.
type refusal struct {
	status        int
	code, message string
}

func (e refusal) Error() string { return e.message }

func (h *agentHandler) fail(w http.ResponseWriter, err error) {
	var refused refusal
	switch {
	case errors.As(err, &refused):
		writeError(w, refused.status, refused.code, refused.message)
	case errors.Is(err, identity.ErrBadAgentCode):
		writeError(w, http.StatusNotFound, "bad_code", "No login is waiting with this code. Codes expire after 10 minutes.")
	case errors.Is(err, identity.ErrDecided):
		writeError(w, http.StatusConflict, "already_decided", "Somebody already decided this request, or it expired.")
	case errors.Is(err, identity.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "This does not exist.")
	default:
		h.identityHandler.fail(w, err)
	}
}

func (h *agentHandler) startLogin(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name string `json:"name"`
	}
	if !readBody(w, r, &input) {
		return
	}
	token, code, expires, err := h.service.StartAgentLogin(r.Context(), input.Name, clientIP(r))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"token": token, "userCode": code, "expiresAt": expires}})
}

func (h *agentHandler) whoami(w http.ResponseWriter, r *http.Request) {
	agent := sessionFrom(r.Context()).Agent
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"name": agent.Name, "organizationId": agent.OrganizationID, "organizationName": agent.OrganizationName, "connectedBy": agent.OwnerEmail,
		"mayCollectKeys": agent.OwnerRole.IsCustomer(), "expiresAt": agent.ExpiresAt, "edgeUrl": h.edgeURL}})
}

func (h *agentHandler) logoutAgent(w http.ResponseWriter, r *http.Request) {
	caller := principalFrom(r.Context())
	if _, err := h.service.RevokeAgent(r.Context(), caller, caller.UserID, clientIP(r)); err != nil {
		h.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// operations lists what this AI may call, sorted by name.
func (h *agentHandler) operations(w http.ResponseWriter, r *http.Request) {
	type listed struct {
		operation
		Method string `json:"method"`
		Path   string `json:"path"`
	}
	agent, items := sessionFrom(r.Context()).Agent, []listed{}
	for pattern, operation := range operations {
		if !agent.Owner().Can(rules[pattern].permission) || operation.Secret && !agent.OwnerRole.IsCustomer() {
			continue
		}
		method, path, _ := strings.Cut(pattern, " ")
		if operation.Fields == nil {
			operation.Fields = []field{}
		}
		items = append(items, listed{operation: operation, Method: method, Path: path})
	}
	slices.SortFunc(items, func(a, b listed) int { return strings.Compare(a.Name, b.Name) })
	writeJSON(w, http.StatusOK, map[string]any{"data": items})
}

func (h *agentHandler) lookup(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Code string `json:"code"`
	}
	if !readBody(w, r, &input) {
		return
	}
	login, err := h.service.AgentLogin(r.Context(), principalFrom(r.Context()), input.Code)
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": login})
}

func (h *agentHandler) connect(w http.ResponseWriter, r *http.Request) {
	var input identity.ConnectAgentInput
	if !readBody(w, r, &input) {
		return
	}
	agent, err := h.service.ConnectAgent(r.Context(), principalFrom(r.Context()), input, clientIP(r))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": agent})
}

func (h *agentHandler) list(w http.ResponseWriter, r *http.Request) {
	agents, err := h.service.Agents(r.Context(), principalFrom(r.Context()))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, listPayload(agents, "postgresql"))
}

func (h *agentHandler) revoke(w http.ResponseWriter, r *http.Request) {
	agent, err := h.service.RevokeAgent(r.Context(), principalFrom(r.Context()), r.PathValue("agentID"), clientIP(r))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": agent})
}

// collect hands out the secret of a key that an AI created. It works once.
func (h *agentHandler) collect(w http.ResponseWriter, r *http.Request) {
	session := sessionFrom(r.Context())
	key, err := h.key(r.Context(), session.OrganizationID, r.PathValue("apiKeyID"))
	if err != nil {
		h.fail(w, err)
		return
	}
	created, err := h.platform.CollectAPIKeySecret(r.Context(), key.ID)
	if errors.Is(err, platform.ErrInactive) {
		err = refusal{http.StatusConflict, "already_collected", "Somebody already collected the secret of this key, or the key was revoked. Create a new key instead."}
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	if session.Agent == nil { // the gate records what AI tools do
		event := eventOf(r, session, operations["POST /api/v1/api-keys/{apiKeyID}/secret"], nil)
		event.OrganizationID, event.ResourceID, event.Outcome = key.Organization, key.ID, "success"
		event.Reason += ": " + key.Name
		h.append(context.WithoutCancel(r.Context()), event)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": created.Record, "secret": created.Secret, "meta": map[string]string{"edgeUrl": h.edgeURL}})
}

// submit stores a call that needs an approval and answers 202.
func (h *agentHandler) submit(operation operation) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		agent := *sessionFrom(r.Context()).Agent
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "The request body is too large.")
			return
		}
		reason, err := url.PathUnescape(r.Header.Get(reasonHeader))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_reason", reasonHeader+" must be percent-encoded.")
			return
		}
		takesBody := slices.ContainsFunc(operation.Fields, func(field field) bool { return field.In == "body" })
		if text := string(bytes.TrimSpace(body)); !takesBody && text != "" && text != "{}" {
			h.fail(w, refusal{http.StatusBadRequest, "unexpected_body", "This operation takes no request body."})
			return
		} else if !takesBody {
			body = nil
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		summary, err := operation.describe(h, r, agent)
		if err != nil {
			h.fail(w, err)
			return
		}
		request, err := h.service.SubmitRequest(r.Context(), agent, identity.AgentRequest{Operation: operation.Name, Method: r.Method, Path: r.URL.EscapedPath(),
			Body: string(body), Summary: summary, Reason: reason})
		if err != nil {
			h.fail(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"data": request})
	}
}

func (h *agentHandler) ownRequests(w http.ResponseWriter, r *http.Request) {
	agent := sessionFrom(r.Context()).Agent
	requests, err := h.service.Requests(r.Context(), "", agent.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	for index := range requests {
		requests[index] = requests[index].SeenBy(agent.Owner())
	}
	writeJSON(w, http.StatusOK, listPayload(requests, "postgresql"))
}

// decider returns the operation of a request if this person may decide on it:
// they need the permission that the change itself needs.
func decider(person identity.Principal, request identity.AgentRequest) (operation, bool) {
	for pattern, operation := range operations {
		if operation.Name == request.Operation {
			return operation, person.Can(rules[pattern].permission) && (!person.Role.IsCustomer() || person.OrganizationID == request.OrganizationID)
		}
	}
	return operation{}, false
}

func (h *agentHandler) requests(w http.ResponseWriter, r *http.Request) {
	person := principalFrom(r.Context())
	requests, err := h.service.Requests(r.Context(), person.OrganizationID, "")
	if err != nil {
		h.fail(w, err)
		return
	}
	requests = slices.DeleteFunc(requests, func(request identity.AgentRequest) bool { _, may := decider(person, request); return !may })
	for index := range requests {
		requests[index] = requests[index].SeenBy(person)
	}
	writeJSON(w, http.StatusOK, listPayload(requests, "postgresql"))
}

func (h *agentHandler) approve(w http.ResponseWriter, r *http.Request) { h.decide(w, r, true) }
func (h *agentHandler) reject(w http.ResponseWriter, r *http.Request)  { h.decide(w, r, false) }

func (h *agentHandler) decide(w http.ResponseWriter, r *http.Request, approve bool) {
	session := sessionFrom(r.Context())
	request, err := h.service.Request(r.Context(), r.PathValue("requestID"))
	if err != nil {
		h.fail(w, err)
		return
	}
	operation, may := decider(session.Principal, request)
	if !may {
		h.fail(w, identity.ErrNotFound)
		return
	}
	// From here on the decision is made, even if the browser goes away.
	ctx := context.WithoutCancel(r.Context())
	if request, err = h.service.DecideRequest(ctx, session.Principal, request.ID, approve); err != nil {
		h.fail(w, err)
		return
	}
	event := eventOf(r, session, operation, []byte(request.Body))
	event.OrganizationID, event.RequestID, event.Reason = request.OrganizationID, request.ID, request.Summary
	event.ResourceID, event.AfterState["ai"] = request.ID, request.AgentName
	if approve {
		answer := h.run(ctx, r, session, request)
		event.AfterState["decision"] = "approved"
		h.note(ctx, event, answer)
		if request, err = h.service.FinishRequest(ctx, request.ID, answer.status < 400, answer.decode().Error.Message); err != nil {
			h.fail(w, err)
			return
		}
	} else {
		event.AfterState["decision"], event.Outcome = "rejected", "denied"
		h.append(ctx, event)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": request.SeenBy(session.Principal)})
}

// run sends the stored request through the same rules as any other request of
// the person who approved it.
func (h *agentHandler) run(ctx context.Context, r *http.Request, session identity.Session, request identity.AgentRequest) *answer {
	result := &answer{header: http.Header{}}
	replay, err := http.NewRequestWithContext(ctx, request.Method, request.Path, strings.NewReader(request.Body))
	if err != nil {
		writeError(result, http.StatusInternalServerError, "invalid_request", "The stored request is not valid.")
		return result
	}
	replay.RemoteAddr = r.RemoteAddr
	replay.Header.Set("X-Forwarded-For", r.Header.Get("X-Forwarded-For"))
	_, pattern := h.gate.mux.Handler(replay)
	h.gate.servePerson(result, replay, pattern, session)
	return result
}

// answer keeps a response, so that its outcome can be recorded.
type answer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *answer) Header() http.Header { return a.header }

func (a *answer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *answer) Write(data []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(data)
}

type answerContent struct {
	Data  struct{ ID, Name, Email, Summary string }
	Error struct{ Message string }
}

func (a *answer) decode() (content answerContent) {
	_ = json.Unmarshal(a.body.Bytes(), &content)
	return content
}

// recorded writes an audit event for every change that an AI makes or asks for.
func (h *agentHandler) recorded(operation operation, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "The request body is too large.")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		result := &answer{header: w.Header()}
		next.ServeHTTP(result, r)

		session := sessionFrom(r.Context())
		event := eventOf(r, session, operation, body)
		event.AfterState["ai"] = session.Agent.Name
		var named struct{ Name, Email string }
		_ = json.Unmarshal(body, &named)
		content := result.decode()
		if subject := cmp.Or(content.Data.Email, content.Data.Name, named.Email, named.Name); subject != "" {
			event.Reason += ": " + subject
		}
		if result.status == http.StatusAccepted {
			event.Reason, event.AfterState["decision"] = content.Data.Summary, "waiting"
		}
		if reason, err := url.PathUnescape(r.Header.Get(reasonHeader)); err == nil && reason != "" {
			event.AfterState["reason"] = reason
		}
		h.note(context.WithoutCancel(r.Context()), event, result)
		w.WriteHeader(cmp.Or(result.status, http.StatusOK))
		_, _ = w.Write(result.body.Bytes())
	})
}

func eventOf(r *http.Request, session identity.Session, operation operation, body []byte) platform.AppendAuditEventInput {
	var input map[string]any
	_ = json.Unmarshal(body, &input)
	resource, _, _ := strings.Cut(operation.Name, ".")
	summary, _, _ := strings.Cut(operation.Summary, ".")
	event := platform.AppendAuditEventInput{OrganizationID: session.OrganizationID, ActorID: session.UserID, ActorEmail: session.Email, Action: operation.Name,
		ResourceType: resource, RiskLevel: "medium", Source: platform.AuditSourceAgent, Reason: summary,
		IPAddress: clientIP(r), UserAgent: r.UserAgent(), AfterState: map[string]any{"input": input, "actorRole": session.Role}}
	if operation.Approval {
		event.RiskLevel = "high"
	}
	if _, err := netip.ParseAddr(event.IPAddress); err != nil {
		event.IPAddress = ""
	}
	if len(event.UserAgent) > 200 {
		event.UserAgent = event.UserAgent[:200]
	}
	return event
}

// note completes an event with the outcome of the request and stores it.
func (h *agentHandler) note(ctx context.Context, event platform.AppendAuditEventInput, result *answer) {
	content := result.decode()
	id, message := content.Data.ID, content.Error.Message
	switch {
	case result.status < 400:
		event.Outcome = "success"
	case result.status == http.StatusUnauthorized || result.status == http.StatusForbidden:
		event.Outcome = "denied"
	default:
		event.Outcome = "failure"
	}
	event.AfterState["status"] = result.status
	if message != "" {
		event.AfterState["error"] = message
	}
	if event.ResourceID == "" {
		event.ResourceID = id
	}
	if event.ResourceID == "" {
		event.ResourceID = "-"
	}
	if event.OrganizationID == "" { // the AI has just created it
		event.OrganizationID = id
	}
	h.append(ctx, event)
}

func (h *agentHandler) append(ctx context.Context, event platform.AppendAuditEventInput) {
	if h.audit == nil || event.OrganizationID == "" {
		h.logger.Warn("AI action outside an organization", "action", event.Action, "actor", event.ActorID, "outcome", event.Outcome)
		return
	}
	if _, err := h.audit.Append(ctx, event); err != nil {
		h.logger.Error("AI action not recorded", "action", event.Action, "actor", event.ActorID, "outcome", event.Outcome, "error", err)
	}
}

// activity is the readable side of the audit events above.
func (h *agentHandler) activity(w http.ResponseWriter, r *http.Request) {
	type entry struct {
		ID             string    `json:"id"`
		CreatedAt      time.Time `json:"createdAt"`
		OrganizationID string    `json:"organizationId"`
		Actor          string    `json:"actor"`
		AI             string    `json:"ai"`
		Operation      string    `json:"operation"`
		Summary        string    `json:"summary"`
		Outcome        string    `json:"outcome"`
		Decision       string    `json:"decision"` // waiting, approved or rejected; empty for a direct action
		Error          string    `json:"error"`
	}
	if h.audit == nil {
		writeJSON(w, http.StatusOK, listPayload([]entry{}, "none"))
		return
	}
	viewer := principalFrom(r.Context())
	events, err := h.audit.AgentActivity(r.Context(), viewer.OrganizationID)
	if err != nil {
		writePlatformError(w, err, "activity_unavailable", "The activity could not be loaded.")
		return
	}
	entries := make([]entry, len(events))
	for index, event := range events {
		text := func(name string) string { value, _ := event.AfterState[name].(string); return value }
		entries[index] = entry{ID: event.ID, CreatedAt: event.CreatedAt, OrganizationID: event.OrganizationID, Actor: event.ActorEmail, AI: text("ai"),
			Operation: event.Action, Summary: event.Reason, Outcome: event.Outcome, Decision: text("decision"), Error: text("error")}
		if viewer.Role.IsCustomer() && (strings.HasPrefix(event.ActorID, "agent_") || !identity.Role(text("actorRole")).IsCustomer()) {
			entries[index].Actor = "" // the names of staff stay internal
		}
	}
	writeJSON(w, http.StatusOK, listPayload(entries, "audit"))
}

func (h *agentHandler) key(ctx context.Context, organizationID, id string) (platform.APIKey, error) {
	keys, err := h.platform.ListAPIKeys(ctx, platform.APIKeyFilter{ID: id, OrganizationID: organizationID})
	if err == nil && len(keys) == 0 {
		err = refusal{http.StatusNotFound, "key_not_found", "The API key does not exist."}
	}
	if err != nil {
		return platform.APIKey{}, err
	}
	return keys[0], nil
}

func describeRevoke(h *agentHandler, r *http.Request, agent identity.Agent) (string, error) {
	key, err := h.key(r.Context(), agent.OrganizationID, r.PathValue("apiKeyID"))
	if err != nil {
		return "", err
	}
	if key.Status != "active" {
		return "", refusal{http.StatusConflict, "api_key_not_active", "Only an active API key can be revoked."}
	}
	return fmt.Sprintf("Revoke the API key %s (%s…) of project %s. Programs that use it stop working at once.", quoted(key.Name), key.Prefix, quoted(key.Project)), nil
}

// quoted keeps text that an AI may have chosen apart from the sentence around
// it: it can neither close the quotes nor, with invisible characters, change
// the direction in which the rest is read.
func quoted(text string) string {
	text = strings.Map(func(char rune) rune {
		switch {
		case char == '“' || char == '”':
			return '"'
		case !unicode.IsPrint(char):
			return -1
		}
		return char
	}, strings.Join(strings.Fields(text), " "))
	if characters := []rune(text); len(characters) > maxQuoted {
		text = string(characters[:maxQuoted]) + "…"
	}
	return "“" + text + "”"
}

func (h *agentHandler) member(r *http.Request, agent identity.Agent) (identity.User, error) {
	owner := agent.Owner()
	users, err := h.service.Users(r.Context(), owner, agent.OrganizationID)
	if err != nil {
		return identity.User{}, err
	}
	index := slices.IndexFunc(users, func(user identity.User) bool { return user.ID == r.PathValue("userID") })
	if index < 0 {
		return identity.User{}, refusal{http.StatusNotFound, "user_not_found", "The account does not exist."}
	}
	return users[index], nil
}

func describeMember(sentence string) func(*agentHandler, *http.Request, identity.Agent) (string, error) {
	return func(h *agentHandler, r *http.Request, agent identity.Agent) (string, error) {
		user, err := h.member(r, agent)
		return fmt.Sprintf(sentence, nameOf(user)), err
	}
}

func nameOf(user identity.User) string { return user.Email + " (" + quoted(user.DisplayName) + ")" }

func describeRole(h *agentHandler, r *http.Request, agent identity.Agent) (string, error) {
	var input roleInput
	if err := decodeJSON(r, &input); err != nil {
		return "", errInvalidBody
	}
	user, err := h.member(r, agent)
	if err != nil {
		return "", err
	}
	switch {
	case !input.Role.IsCustomer():
		return "", refusal{http.StatusUnprocessableEntity, "invalid_role", "The role must be customer_admin or customer_member."}
	case input.Role == user.Role:
		return "", refusal{http.StatusConflict, "same_role", "The person already has this role."}
	case input.Role == identity.CustomerAdmin:
		return "Make " + nameOf(user) + " an administrator of the company. They can then manage people, projects and keys, and approve AI requests.", nil
	}
	return "Take the administrator role away from " + nameOf(user) + ". They can then only read.", nil
}

var errInvalidBody = refusal{http.StatusBadRequest, "invalid_json", "The request body must be valid JSON."}

func (h *agentHandler) currency(ctx context.Context, organizationID, asked string) (string, error) {
	if h.ledger == nil {
		return "", refusal{http.StatusServiceUnavailable, "billing_not_configured", "Billing needs PostgreSQL."}
	}
	accounts, err := h.ledger.Accounts(ctx)
	if err != nil {
		return "", err
	}
	for _, account := range accounts {
		if account.OrganizationID == organizationID {
			return account.Currency, nil
		}
	}
	if asked == "" {
		return "CNY", nil
	}
	return asked, nil
}

func describeEntry(h *agentHandler, r *http.Request, agent identity.Agent) (string, error) {
	var input entryInput
	if err := decodeJSON(r, &input); err != nil {
		return "", errInvalidBody
	}
	currency, err := h.currency(r.Context(), agent.OrganizationID, input.Currency)
	if err != nil {
		return "", err
	}
	verb := map[string]string{ledger.KindTopup: "Top up %s for %s.", ledger.KindRefund: "Refund %s to %s.", ledger.KindAdjustment: "Correct the balance by %s for %s."}[input.Kind]
	if utf8.RuneCountInString(input.Note) > maxQuoted {
		return "", refusal{http.StatusUnprocessableEntity, "note_too_long", fmt.Sprintf("Keep the note under %d characters.", maxQuoted)}
	}
	if verb == "" || input.AmountMicros == 0 || input.AmountMicros < 0 && input.Kind != ledger.KindAdjustment || strings.TrimSpace(input.IdempotencyKey) == "" {
		return "", refusal{http.StatusUnprocessableEntity, "invalid_entry", "Send kind (topup, refund or adjustment), amountMicros and idempotencyKey. Only an adjustment may be negative."}
	}
	entries, err := h.ledger.Entries(r.Context(), agent.OrganizationID, 500)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(entries, func(entry ledger.Entry) bool { return entry.IdempotencyKey == input.IdempotencyKey }) {
		return "", refusal{http.StatusConflict, "already_booked", "An entry with this idempotencyKey is already booked."}
	}
	summary := fmt.Sprintf(verb, money(input.AmountMicros, currency), quoted(agent.OrganizationName))
	if strings.TrimSpace(input.Note) != "" {
		summary += " Note: " + quoted(input.Note)
	}
	return summary, nil
}

func describePrice(h *agentHandler, r *http.Request, agent identity.Agent) (string, error) {
	var input priceInput
	if err := decodeJSON(r, &input); err != nil {
		return "", errInvalidBody
	}
	if input.InputMicrosPerMillion == nil || input.CachedInputMicrosPerMillion == nil || input.OutputMicrosPerMillion == nil ||
		*input.InputMicrosPerMillion < 0 || *input.CachedInputMicrosPerMillion < 0 || *input.OutputMicrosPerMillion < 0 {
		return "", refusal{http.StatusUnprocessableEntity, "invalid_price", "Input, cached input and output prices are all required and cannot be negative."}
	}
	currency, err := h.currency(r.Context(), agent.OrganizationID, input.Currency)
	if err != nil {
		return "", err
	}
	if input.Currency != "" && input.Currency != currency || input.Currency == "" && currency != "CNY" {
		return "", refusal{http.StatusUnprocessableEntity, "wrong_currency", "The account of this company is in " + currency + ". Send that currency."}
	}
	models, err := h.ledger.Models(r.Context(), []string{input.ModelID})
	if err != nil {
		return "", err
	}
	if len(models) == 0 {
		return "", refusal{http.StatusNotFound, "model_not_found", "The model does not exist or is switched off."}
	}
	prices, err := h.ledger.Prices(r.Context())
	if err != nil {
		return "", err
	}
	three := func(input, cached, output int64) string {
		return fmt.Sprintf("input %s, cached input %s, output %s", money(input, currency), money(cached, currency), money(output, currency))
	}
	// The newest price of the company counts, then the newest standard price.
	now := "none yet, so the model cannot be used"
	for _, own := range []bool{false, true} {
		for _, price := range slices.Backward(prices) {
			if price.ModelID == input.ModelID && price.Currency == currency && (own && price.OrganizationID != nil && *price.OrganizationID == agent.OrganizationID || !own && price.OrganizationID == nil) {
				now = three(price.InputMicrosPerMillion, price.CachedInputMicrosPerMillion, price.OutputMicrosPerMillion)
			}
		}
	}
	return fmt.Sprintf("Set the price of %s for %s, per million tokens: %s. Current price: %s.", input.ModelID, quoted(agent.OrganizationName),
		three(*input.InputMicrosPerMillion, *input.CachedInputMicrosPerMillion, *input.OutputMicrosPerMillion), now), nil
}

// money writes micros the way people read amounts, without rounding.
func money(micros int64, currency string) string {
	sign, amount := "", uint64(micros)
	if micros < 0 {
		sign, amount = "-", -amount
	}
	whole := strconv.FormatUint(amount/1_000_000, 10)
	for position := len(whole) - 3; position > 0; position -= 3 {
		whole = whole[:position] + "," + whole[position:]
	}
	fraction := strings.TrimRight(fmt.Sprintf("%06d", amount%1_000_000), "0")
	for len(fraction) < 2 {
		fraction += "0"
	}
	if currency == "CNY" {
		return sign + "¥" + whole + "." + fraction
	}
	return sign + currency + " " + whole + "." + fraction
}
