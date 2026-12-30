package identity

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/topoai/aethergate/internal/ledger"
)

const (
	requestLifetime    = 7 * 24 * time.Hour
	maxPendingRequests = 50
)

var ErrDecided = errors.New("somebody already decided this request, or it expired")

// AgentRequest is a risky change that an AI asked for. It holds the exact HTTP
// request that runs when a person approves.
type AgentRequest struct {
	ID               string     `json:"id"`
	AgentID          string     `json:"agentId"`
	AgentName        string     `json:"agentName"`
	OrganizationID   string     `json:"organizationId"`
	OrganizationName string     `json:"organizationName"`
	Operation        string     `json:"operation"`
	Method           string     `json:"method"`
	Path             string     `json:"path"`
	Body             string     `json:"body"`
	Summary          string     `json:"summary"` // what it does, written by the API
	Reason           string     `json:"reason"`  // why, written by the AI
	Status           string     `json:"status"`  // pending, running, done, failed, rejected or expired
	Result           string     `json:"result"`
	CreatedAt        time.Time  `json:"createdAt"`
	ExpiresAt        time.Time  `json:"expiresAt"`
	DecidedAt        *time.Time `json:"decidedAt"`
	DecidedBy        string     `json:"decidedBy"`

	decidedByStaff bool
}

// SeenBy hides the names of staff from customers.
func (r AgentRequest) SeenBy(viewer Principal) AgentRequest {
	if viewer.Role.IsCustomer() && r.decidedByStaff {
		r.DecidedBy = ""
	}
	return r
}

const requestColumns = `
	SELECT r.id, r.agent_id, t.name, r.organization_id, o.name, r.operation, r.method, r.path, r.body, r.summary, r.reason,
	       CASE WHEN r.status = 'pending' AND r.expires_at <= now() THEN 'expired' ELSE r.status END,
	       r.result, r.created_at, r.expires_at, r.decided_at, COALESCE(r.decided_by, ''),
	       NOT EXISTS (SELECT 1 FROM users d WHERE d.email = r.decided_by AND d.organization_id = r.organization_id)
	FROM agent_requests r
	JOIN agent_tokens t ON t.id = r.agent_id
	JOIN organizations o ON o.id = r.organization_id `

func scanRequest(row pgx.CollectableRow) (AgentRequest, error) {
	var request AgentRequest
	err := row.Scan(&request.ID, &request.AgentID, &request.AgentName, &request.OrganizationID, &request.OrganizationName, &request.Operation, &request.Method,
		&request.Path, &request.Body, &request.Summary, &request.Reason, &request.Status, &request.Result, &request.CreatedAt, &request.ExpiresAt, &request.DecidedAt, &request.DecidedBy,
		&request.decidedByStaff)
	return request, err
}

func (s *Service) requests(ctx context.Context, condition string, arguments ...any) ([]AgentRequest, error) {
	rows, err := s.pool.Query(ctx, requestColumns+condition, arguments...)
	if err != nil {
		return nil, fmt.Errorf("list agent requests: %w", err)
	}
	return pgx.CollectRows(rows, scanRequest)
}

// SubmitRequest stores a request for a person to decide on. Asking for the same
// thing again returns the request that is already waiting.
func (s *Service) SubmitRequest(ctx context.Context, agent Agent, input AgentRequest) (AgentRequest, error) {
	input.Reason = strings.TrimSpace(input.Reason)
	if length := utf8.RuneCountInString(input.Reason); length == 0 || length > 500 {
		return AgentRequest{}, InputError("Give a reason of at most 500 characters. The person who decides reads it.")
	}
	id := ledger.NewID("areq_")
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// One at a time per AI, so that repeating a call never stores it twice.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM agent_tokens WHERE id = $1 FOR UPDATE`, agent.ID); err != nil {
			return err
		}
		var pending int
		var same string
		if err := tx.QueryRow(ctx, `
			SELECT count(*), COALESCE(max(id) FILTER (WHERE agent_id = $2 AND method = $3 AND path = $4 AND body = $5), '')
			FROM agent_requests WHERE organization_id = $1 AND status = 'pending' AND expires_at > now()`,
			agent.OrganizationID, agent.ID, input.Method, input.Path, input.Body).Scan(&pending, &same); err != nil {
			return err
		}
		if same != "" {
			id = same
			return nil
		}
		if pending >= maxPendingRequests {
			return InputError(fmt.Sprintf("%d requests already wait for a decision. Ask a person to decide on them first.", pending))
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_requests (id, agent_id, organization_id, operation, method, path, body, summary, reason, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now() + make_interval(secs => $10))`,
			id, agent.ID, agent.OrganizationID, input.Operation, input.Method, input.Path, input.Body, input.Summary, input.Reason, requestLifetime.Seconds())
		return err
	})
	if err != nil {
		return AgentRequest{}, err
	}
	return s.Request(ctx, id)
}

// Requests lists what AI tools asked for, waiting ones first. Empty arguments
// mean all organizations and all AI tools.
func (s *Service) Requests(ctx context.Context, organizationID, agentID string) ([]AgentRequest, error) {
	return s.requests(ctx, `WHERE ($1 = '' OR r.organization_id = $1) AND ($2 = '' OR r.agent_id = $2)
		ORDER BY (r.status = 'pending' AND r.expires_at > now()) DESC, r.created_at DESC LIMIT 200`, organizationID, agentID)
}

func (s *Service) Request(ctx context.Context, id string) (AgentRequest, error) {
	requests, err := s.requests(ctx, `WHERE r.id = $1`, id)
	if err == nil && len(requests) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return AgentRequest{}, err
	}
	return requests[0], nil
}

// DecideRequest claims a waiting request for one person. After an approval the
// caller runs it and then calls FinishRequest.
func (s *Service) DecideRequest(ctx context.Context, actor Principal, id string, approve bool) (AgentRequest, error) {
	status := "rejected"
	if approve {
		status = "running"
	}
	tag, err := s.pool.Exec(ctx, `UPDATE agent_requests SET status = $2, decided_at = now(), decided_by = $3 WHERE id = $1 AND status = 'pending' AND expires_at > now()`, id, status, actor.Email)
	if err != nil {
		return AgentRequest{}, fmt.Errorf("decide agent request: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return AgentRequest{}, ErrDecided
	}
	return s.Request(ctx, id)
}

func (s *Service) FinishRequest(ctx context.Context, id string, succeeded bool, result string) (AgentRequest, error) {
	status := "failed"
	if succeeded {
		status = "done"
	}
	if _, err := s.pool.Exec(ctx, `UPDATE agent_requests SET status = $2, result = $3 WHERE id = $1 AND status = 'running'`, id, status, result); err != nil {
		return AgentRequest{}, fmt.Errorf("finish agent request: %w", err)
	}
	return s.Request(ctx, id)
}

// dropRequests rejects what revoked AI tools still wait for.
func dropRequests(ctx context.Context, tx pgx.Tx, actor string) error {
	_, err := tx.Exec(ctx, `
		UPDATE agent_requests SET status = 'rejected', decided_at = now(), decided_by = $1, result = 'The AI was disconnected.'
		WHERE status = 'pending' AND agent_id IN (SELECT id FROM agent_tokens WHERE revoked_at IS NOT NULL)`, actor)
	return err
}
