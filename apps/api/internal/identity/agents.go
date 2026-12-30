package identity

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/topoai/aethergate/internal/ledger"
)

// AgentTokenPrefix marks the credentials of AI tools. The Console lets only
// these through to the API, and secret scanners can find a leaked one.
const AgentTokenPrefix = "ag_agent_"

const (
	agentLoginLifetime = 10 * time.Minute
	maxWaitingLogins   = 500
	maxAgentDays       = 90
)

var (
	ErrAgentWaiting = errors.New("nobody has approved this login yet")
	ErrBadAgentCode = errors.New("no login is waiting with this code")
)

// Agent is an AI tool that a person connected.
type Agent struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	OrganizationID   string     `json:"organizationId"` // empty until the AI has created the organization
	OrganizationName string     `json:"organizationName"`
	OwnerEmail       string     `json:"ownerEmail"`
	OwnerRole        Role       `json:"ownerRole"`
	Status           string     `json:"status"` // active, expired or revoked
	ApprovedAt       time.Time  `json:"approvedAt"`
	ExpiresAt        time.Time  `json:"expiresAt"`
	LastUsedAt       *time.Time `json:"lastUsedAt"`

	owner Principal
}

// Owner is the person who connected the AI. An AI never may do more than they do.
func (a Agent) Owner() Principal { return a.owner }

// principal is what the AI acts as: an administrator of its one organization.
// Without an organization it can do nothing, see Principal.Can.
func (a Agent) principal() Principal {
	return Principal{UserID: a.ID, Email: a.OwnerEmail + " (AI: " + a.Name + ")", DisplayName: a.Name,
		Role: CustomerAdmin, OrganizationID: a.OrganizationID, OrganizationName: a.OrganizationName}
}

// AgentLogin is an AI that waits for a person to approve it.
type AgentLogin struct {
	Name          string    `json:"name"`
	RequestedFrom string    `json:"requestedFrom"`
	CreatedAt     time.Time `json:"createdAt"`
	ExpiresAt     time.Time `json:"expiresAt"`
}

func cleanAgentName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 60 || strings.ContainsFunc(name, func(char rune) bool { return !unicode.IsPrint(char) }) {
		return "", InputError("Name the AI tool with 1 to 60 characters.")
	}
	return name, nil
}

// newUserCode has no vowels and no characters that look alike.
func newUserCode() string {
	const alphabet = "BCDFGHJKLMNPQRSTVWXZ"
	code := make([]byte, 0, 9)
	for index := range 8 {
		if index == 4 {
			code = append(code, '-')
		}
		position, _ := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet)))) // never fails since Go 1.24
		code = append(code, alphabet[position.Int64()])
	}
	return string(code)
}

func normalizeUserCode(code string) string {
	code = strings.Map(func(char rune) rune {
		if char == '-' || unicode.IsSpace(char) {
			return -1
		}
		return unicode.ToUpper(char)
	}, code)
	if len(code) != 8 {
		return ""
	}
	return code[:4] + "-" + code[4:]
}

// StartAgentLogin returns a credential that is useless until a signed-in person
// enters the code. The AI never sees anybody's password.
func (s *Service) StartAgentLogin(ctx context.Context, name, ip string) (token, code string, expires time.Time, err error) {
	if name, err = cleanAgentName(name); err != nil {
		return "", "", time.Time{}, err
	}
	secret, _ := newToken()
	token, code = AgentTokenPrefix+secret, newUserCode()
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM agent_tokens WHERE approved_at IS NULL AND expires_at < now()`); err != nil {
			return err
		}
		// Anybody can start a login, so the number that may wait is limited.
		return tx.QueryRow(ctx, `
			INSERT INTO agent_tokens (id, token_digest, name, user_code, requested_from, expires_at)
			SELECT $1, $2::bytea, $3, $4, $5, now() + make_interval(secs => $6)
			WHERE (SELECT count(*) FROM agent_tokens WHERE approved_at IS NULL) < $7
			RETURNING expires_at`, ledger.NewID("agent_"), digest(token), name, code, ip, agentLoginLifetime.Seconds(), maxWaitingLogins).Scan(&expires)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", time.Time{}, ErrTooManyAttempts
	}
	return token, code, expires, err
}

const agentColumns = `
	SELECT t.id, t.name, COALESCE(o.id, ''), COALESCE(o.name, ''),
	       CASE WHEN t.revoked_at IS NOT NULL THEN 'revoked' WHEN t.expires_at <= now() THEN 'expired' ELSE 'active' END,
	       t.approved_at, t.expires_at, t.last_used_at, u.id, u.email, u.display_name, u.role, COALESCE(u.organization_id, '')
	FROM agent_tokens t
	JOIN users u ON u.id = t.owner_id
	LEFT JOIN organizations o ON o.id = t.organization_id OR o.created_by_agent = t.id `

func scanAgent(row pgx.CollectableRow) (Agent, error) {
	var agent Agent
	err := row.Scan(&agent.ID, &agent.Name, &agent.OrganizationID, &agent.OrganizationName, &agent.Status, &agent.ApprovedAt, &agent.ExpiresAt, &agent.LastUsedAt,
		&agent.owner.UserID, &agent.owner.Email, &agent.owner.DisplayName, &agent.owner.Role, &agent.owner.OrganizationID)
	agent.OwnerEmail, agent.OwnerRole = agent.owner.Email, agent.owner.Role
	return agent, err
}

// AgentSession returns the AI behind a credential. Its owner's role and status
// are read every time, so an AI loses access together with its owner.
func (s *Service) AgentSession(ctx context.Context, token string) (Session, error) {
	if !strings.HasPrefix(token, AgentTokenPrefix) || len(token) > 100 {
		return Session{}, ErrNoSession
	}
	tokenDigest := digest(token)
	rows, err := s.pool.Query(ctx, agentColumns+`
		WHERE t.token_digest = $1 AND t.revoked_at IS NULL AND t.expires_at > now() AND u.status = 'active'
		  AND (t.organization_id IS NULL AND o.id IS NULL OR o.deleted_at IS NULL AND o.status <> 'suspended')`, tokenDigest)
	if err != nil {
		return Session{}, fmt.Errorf("load agent: %w", err)
	}
	agent, err := pgx.CollectExactlyOneRow(rows, scanAgent)
	if errors.Is(err, pgx.ErrNoRows) {
		var waiting bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_tokens WHERE token_digest = $1 AND approved_at IS NULL AND expires_at > now())`, tokenDigest).Scan(&waiting); err != nil {
			return Session{}, fmt.Errorf("load agent login: %w", err)
		}
		if waiting {
			return Session{}, ErrAgentWaiting
		}
		return Session{}, ErrNoSession
	}
	if err != nil {
		return Session{}, fmt.Errorf("load agent: %w", err)
	}
	if !agent.owner.mayConnect(agent.OrganizationID) {
		return Session{}, ErrNoSession
	}
	if agent.LastUsedAt == nil || time.Since(*agent.LastUsedAt) > time.Minute {
		if _, err := s.pool.Exec(ctx, `UPDATE agent_tokens SET last_used_at = now() WHERE id = $1`, agent.ID); err != nil {
			return Session{}, fmt.Errorf("note agent use: %w", err)
		}
	}
	return Session{Principal: agent.principal(), Stage: StageFull, Agent: &agent}, nil
}

// mayConnect reports whether p may connect an AI to this organization. Only
// staff may let one create a new organization.
func (p Principal) mayConnect(organizationID string) bool {
	return p.Can(AgentsManage) && (!p.Role.IsCustomer() || p.OrganizationID == organizationID)
}

// AgentLogin shows who is waiting behind a code, before anybody approves it.
func (s *Service) AgentLogin(ctx context.Context, actor Principal, code string) (AgentLogin, error) {
	if !actor.Can(AgentsManage) {
		return AgentLogin{}, ErrForbidden
	}
	subject := "agent:" + actor.UserID
	if err := s.attempt(ctx, subject, maxPasswordAttempts); err != nil {
		return AgentLogin{}, err
	}
	var login AgentLogin
	err := s.pool.QueryRow(ctx, `SELECT name, requested_from, created_at, expires_at FROM agent_tokens WHERE user_code = $1 AND expires_at > now()`,
		normalizeUserCode(code)).Scan(&login.Name, &login.RequestedFrom, &login.CreatedAt, &login.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentLogin{}, ErrBadAgentCode
	}
	if err != nil {
		return AgentLogin{}, err
	}
	return login, s.clearAttempts(ctx, subject)
}

type ConnectAgentInput struct {
	Code           string `json:"code"`
	OrganizationID string `json:"organizationId"` // empty: the AI creates a new organization
	Days           int    `json:"days"`
}

// ConnectAgent turns a waiting login into a working credential.
func (s *Service) ConnectAgent(ctx context.Context, actor Principal, input ConnectAgentInput, ip string) (Agent, error) {
	if actor.Role.IsCustomer() && input.OrganizationID == "" {
		input.OrganizationID = actor.OrganizationID
	}
	if !actor.mayConnect(input.OrganizationID) {
		return Agent{}, ErrForbidden
	}
	if input.Days < 1 || input.Days > maxAgentDays {
		return Agent{}, InputError(fmt.Sprintf("Choose 1 to %d days.", maxAgentDays))
	}
	subject := "agent:" + actor.UserID
	if err := s.attempt(ctx, subject, maxPasswordAttempts); err != nil {
		return Agent{}, err
	}
	var agent Agent
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if input.OrganizationID != "" {
			var usable bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM organizations WHERE id = $1 AND deleted_at IS NULL AND status <> 'suspended')`, input.OrganizationID).Scan(&usable); err != nil {
				return err
			}
			if !usable {
				return InputError("The organization does not exist or is suspended.")
			}
		}
		var id string
		err := tx.QueryRow(ctx, `
			UPDATE agent_tokens SET user_code = NULL, owner_id = $2, organization_id = NULLIF($3, ''),
				approved_at = now(), expires_at = now() + make_interval(days => $4)
			WHERE user_code = $1 AND expires_at > now() RETURNING id`, normalizeUserCode(input.Code), actor.UserID, input.OrganizationID, input.Days).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrBadAgentCode
		}
		if err != nil {
			return err
		}
		if err := record(ctx, tx, "ai_connected", "success", actor.Email, id, ip); err != nil {
			return err
		}
		agent, err = loadAgent(ctx, tx, id)
		return err
	})
	if err != nil {
		return Agent{}, err
	}
	return agent, s.clearAttempts(ctx, subject)
}

func loadAgent(ctx context.Context, tx pgx.Tx, id string) (Agent, error) {
	rows, err := tx.Query(ctx, agentColumns+`WHERE t.id = $1`, id)
	if err != nil {
		return Agent{}, err
	}
	agent, err := pgx.CollectExactlyOneRow(rows, scanAgent)
	if errors.Is(err, pgx.ErrNoRows) {
		return Agent{}, ErrNotFound
	}
	return agent, err
}

// seenBy hides the names of staff from customers.
func (a Agent) seenBy(viewer Principal) Agent {
	if viewer.Role.IsCustomer() && !a.OwnerRole.IsCustomer() {
		a.OwnerEmail = ""
	}
	return a
}

// Agents lists connected AI tools, those that ended included. A customer sees
// every one that works in their organization.
func (s *Service) Agents(ctx context.Context, actor Principal) ([]Agent, error) {
	if !actor.Can(AgentsManage) {
		return nil, ErrForbidden
	}
	rows, err := s.pool.Query(ctx, agentColumns+`WHERE ($1 = '' OR o.id = $1) ORDER BY t.approved_at DESC LIMIT 200`, actor.OrganizationID)
	if err != nil {
		return nil, fmt.Errorf("list agents: %w", err)
	}
	agents, err := pgx.CollectRows(rows, scanAgent)
	for index := range agents {
		agents[index] = agents[index].seenBy(actor)
	}
	return agents, err
}

// RevokeAgent ends a credential at once, and what the AI has asked for. An AI
// may end its own credential; its requests then stay for people to decide.
func (s *Service) RevokeAgent(ctx context.Context, actor Principal, id, ip string) (Agent, error) {
	var agent Agent
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		found, err := loadAgent(ctx, tx, id)
		if err != nil {
			return err
		}
		if actor.UserID != id && (!actor.Can(AgentsManage) || actor.Role.IsCustomer() && actor.OrganizationID != found.OrganizationID) {
			return ErrNotFound // do not reveal other customers' AI tools
		}
		tag, err := tx.Exec(ctx, `UPDATE agent_tokens SET revoked_at = now(), revoked_by = $2 WHERE id = $1 AND revoked_at IS NULL`, id, actor.Email)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			if err := record(ctx, tx, "ai_revoked", "success", actor.Email, id, ip); err != nil {
				return err
			}
			if actor.UserID != id {
				if err := dropRequests(ctx, tx, actor.Email, []string{id}); err != nil {
					return err
				}
			}
		}
		agent, err = loadAgent(ctx, tx, id)
		return err
	})
	return agent.seenBy(actor), err
}

// revokeAgentsOf ends every AI that a person connected. It goes together with
// ending that person's sessions.
func revokeAgentsOf(ctx context.Context, tx pgx.Tx, userID, actor string) error {
	rows, err := tx.Query(ctx, `UPDATE agent_tokens SET revoked_at = now(), revoked_by = $2 WHERE owner_id = $1 AND revoked_at IS NULL RETURNING id`, userID, actor)
	if err != nil {
		return err
	}
	ended, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ended) == 0 {
		return err
	}
	return dropRequests(ctx, tx, actor, ended)
}
