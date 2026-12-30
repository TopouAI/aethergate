package ledger

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Postgres struct{ pool *pgxpool.Pool }

var _ Store = (*Postgres)(nil)

func OpenPostgres(ctx context.Context, databaseURL string, maxConns int32) (*Postgres, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, errors.New("database URL is invalid") // the parse error can echo the password
	}
	// PgBouncer transaction pooling cannot keep prepared statements.
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	config.MaxConns = maxConns
	config.MaxConnLifetime = 30 * time.Minute
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create ledger pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping ledger database: %w", err)
	}
	return &Postgres{pool: pool}, nil
}

func (s *Postgres) Close()                         { s.pool.Close() }
func (s *Postgres) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *Postgres) Authenticate(ctx context.Context, digest [32]byte) (Caller, error) {
	var caller Caller
	err := s.pool.QueryRow(ctx, `
		SELECT k.id, k.organization_id, k.rpm, k.tpm,
		       COALESCE(array_agg(m.model_id) FILTER (WHERE m.model_id IS NOT NULL), '{}')
		FROM api_keys k
		JOIN organizations o ON o.id = k.organization_id AND o.status <> 'suspended' AND o.deleted_at IS NULL
		LEFT JOIN projects p ON p.id = k.project_id
		LEFT JOIN api_key_models m ON m.api_key_id = k.id
		WHERE k.secret_digest = $1 AND k.status = 'active'
		  AND (k.expires_at IS NULL OR k.expires_at > now())
		  AND (k.project_id IS NULL OR (p.status = 'active' AND p.deleted_at IS NULL))
		GROUP BY k.id`, digest[:]).Scan(&caller.APIKeyID, &caller.OrganizationID, &caller.RPM, &caller.TPM, &caller.Models)
	return caller, notFound(err)
}

func (s *Postgres) Models(ctx context.Context, ids []string) ([]Model, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.id, m.provider, m.context_window, m.max_output_tokens, COALESCE(m.modeldock_model, ''),
		       m.modeldock_model IS NOT NULL AND NOT COALESCE((SELECT enabled FROM modeldock_connection), false)
		FROM models m
		WHERE m.id = ANY($1) AND m.status IN ('active', 'preview') ORDER BY m.id`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Model, error) {
		var m Model
		err := row.Scan(&m.ID, &m.Provider, &m.ContextWindow, &m.MaxOutputTokens, &m.ModelDock, &m.Paused)
		return m, err
	})
}

func (s *Postgres) Reserve(ctx context.Context, input ReserveInput) (Reservation, error) {
	var reservation Reservation
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The row lock serializes money decisions per customer, across edges.
		var currency string
		var available int64
		err := tx.QueryRow(ctx, `
			SELECT currency, balance_micros - held_micros FROM ledger_accounts
			WHERE organization_id = $1 FOR UPDATE`, input.Caller.OrganizationID).Scan(&currency, &available)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAccount
		} else if err != nil {
			return err
		}
		var recentRequests, recentTokens int64
		if err := tx.QueryRow(ctx, `
			SELECT count(*), COALESCE(sum(input_tokens + output_tokens), 0)::bigint FROM gateway_requests
			WHERE api_key_id = $1 AND created_at > clock_timestamp() - interval '1 minute'`,
			input.Caller.APIKeyID).Scan(&recentRequests, &recentTokens); err != nil {
			return err
		}
		if recentRequests >= input.Caller.RPM || recentTokens >= input.Caller.TPM {
			return ErrRateLimited
		}
		price, err := scanPrice(tx.QueryRow(ctx, `
			SELECT `+priceColumns+` FROM model_prices
			WHERE model_id = $1 AND currency = $3 AND effective_from <= now()
			  AND (organization_id = $2 OR organization_id IS NULL)
			ORDER BY organization_id NULLS LAST, effective_from DESC, created_at DESC LIMIT 1`,
			input.ModelID, input.Caller.OrganizationID, currency))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoPrice
		} else if err != nil {
			return err
		}
		hold := price.MaxCost(input.MaxInputTokens, input.MaxOutputTokens)
		if available <= 0 || hold > available {
			return ErrInsufficientBalance
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO gateway_requests (id, organization_id, api_key_id, model_id, price_id, stream, hold_micros, created_at, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, clock_timestamp(), clock_timestamp() + $8 * interval '1 millisecond')`,
			input.RequestID, input.Caller.OrganizationID, input.Caller.APIKeyID, input.ModelID, price.ID,
			input.Stream, hold, input.TTL.Milliseconds()); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE ledger_accounts SET held_micros = held_micros + $2, updated_at = now()
			WHERE organization_id = $1`, input.Caller.OrganizationID, hold); err != nil {
			return err
		}
		reservation = Reservation{RequestID: input.RequestID, Price: price, HoldMicros: hold}
		return nil
	})
	return reservation, err
}

// lockRequest takes the account lock before the request lock, matching the
// order used by Reserve so the two cannot deadlock.
func lockRequest(ctx context.Context, tx pgx.Tx, requestID string) (Request, int64, error) {
	var balance int64
	err := tx.QueryRow(ctx, `
		SELECT balance_micros FROM ledger_accounts
		WHERE organization_id = (SELECT organization_id FROM gateway_requests WHERE id = $1)
		FOR UPDATE`, requestID).Scan(&balance)
	if err != nil {
		return Request{}, 0, notFound(err)
	}
	request, err := scanRequest(tx.QueryRow(ctx, `SELECT `+requestColumns+` FROM gateway_requests WHERE id = $1 FOR UPDATE`, requestID))
	return request, balance, notFound(err)
}

func (s *Postgres) Settle(ctx context.Context, requestID string, usage Usage, timing Timing, actor string) (Request, error) {
	if !usage.Valid() {
		return Request{}, ErrInvalid
	}
	var settled Request
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		request, balance, err := lockRequest(ctx, tx, requestID)
		if err != nil {
			return err
		}
		if request.Status == StatusSettled && request.Usage == usage {
			settled = request
			return nil
		}
		if request.Status != StatusReserved && request.Status != StatusNeedsReview {
			return ErrNotOpen
		}
		price, err := scanPrice(tx.QueryRow(ctx, `SELECT `+priceColumns+` FROM model_prices WHERE id = $1`, request.PriceID))
		if err != nil {
			return err
		}
		charge := price.Cost(usage)
		if charge > 0 {
			if _, err := tx.Exec(ctx, `
				INSERT INTO ledger_entries (id, organization_id, kind, amount_micros, balance_after_micros, request_id, idempotency_key, created_by)
				VALUES ($1, $2, 'charge', $3, $4, $5, $6, $7)`,
				NewID("le_"), request.OrganizationID, -charge, balance-charge, requestID, "charge:"+requestID, actor); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE ledger_accounts SET balance_micros = balance_micros - $2, held_micros = held_micros - $3, updated_at = now()
			WHERE organization_id = $1`, request.OrganizationID, charge, request.HoldMicros); err != nil {
			return err
		}
		settled, err = scanRequest(tx.QueryRow(ctx, `
			UPDATE gateway_requests SET status = 'settled', charge_micros = $2, input_tokens = $3,
				cached_input_tokens = $4, output_tokens = $5, reasoning_tokens = $6,
				latency_ms = CASE WHEN $7::bigint > 0 THEN $7 ELSE latency_ms END,
				first_token_ms = CASE WHEN $8::bigint > 0 THEN $8 ELSE first_token_ms END,
				finished_at = clock_timestamp()
			WHERE id = $1 RETURNING `+requestColumns,
			requestID, charge, usage.InputTokens, usage.CachedInputTokens, usage.OutputTokens, usage.ReasoningTokens,
			timing.Latency.Milliseconds(), timing.FirstToken.Milliseconds()))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE api_keys SET last_used_at = now() WHERE id = $1`, request.APIKeyID)
		return err
	})
	return settled, err
}

func (s *Postgres) Release(ctx context.Context, requestID, reason string, timing Timing) (Request, error) {
	return s.close(ctx, requestID, StatusReleased, reason, timing)
}

func (s *Postgres) MarkForReview(ctx context.Context, requestID, reason string, timing Timing) (Request, error) {
	return s.close(ctx, requestID, StatusNeedsReview, reason, timing)
}

func (s *Postgres) close(ctx context.Context, requestID, status, reason string, timing Timing) (Request, error) {
	var closed Request
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		request, _, err := lockRequest(ctx, tx, requestID)
		if err != nil {
			return err
		}
		if request.Status == status {
			closed = request
			return nil
		}
		if request.Status != StatusReserved && !(request.Status == StatusNeedsReview && status == StatusReleased) {
			return ErrNotOpen
		}
		if status == StatusReleased {
			if _, err := tx.Exec(ctx, `
				UPDATE ledger_accounts SET held_micros = held_micros - $2, updated_at = now()
				WHERE organization_id = $1`, request.OrganizationID, request.HoldMicros); err != nil {
				return err
			}
		}
		closed, err = scanRequest(tx.QueryRow(ctx, `
			UPDATE gateway_requests SET status = $2, reason = $3,
				latency_ms = CASE WHEN $4::bigint > 0 THEN $4 ELSE latency_ms END,
				first_token_ms = CASE WHEN $5::bigint > 0 THEN $5 ELSE first_token_ms END,
				finished_at = clock_timestamp()
			WHERE id = $1 RETURNING `+requestColumns,
			requestID, status, reason, timing.Latency.Milliseconds(), timing.FirstToken.Milliseconds()))
		return err
	})
	return closed, err
}

func (s *Postgres) ExpireStale(ctx context.Context) (int64, error) {
	// Holds stay in place, so no account row changes and no account lock is needed.
	tag, err := s.pool.Exec(ctx, `
		UPDATE gateway_requests SET status = 'needs_review', reason = 'expired', finished_at = now()
		WHERE status = 'reserved' AND expires_at < now()`)
	return tag.RowsAffected(), err
}

func (s *Postgres) Post(ctx context.Context, input PostInput) (Entry, error) {
	if err := input.validate(); err != nil {
		return Entry{}, err
	}
	currency := input.Currency
	if currency == "" {
		currency = "CNY"
	}
	var entry Entry
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO ledger_accounts (organization_id, currency) VALUES ($1, $2)
			ON CONFLICT (organization_id) DO NOTHING`, input.OrganizationID, currency); err != nil {
			return err
		}
		var balance int64
		var actual string
		if err := tx.QueryRow(ctx, `
			SELECT balance_micros, currency FROM ledger_accounts WHERE organization_id = $1 FOR UPDATE`,
			input.OrganizationID).Scan(&balance, &actual); err != nil {
			return err
		}
		if input.Currency != "" && input.Currency != actual {
			return ErrInvalid
		}
		existing, err := scanEntry(tx.QueryRow(ctx, `
			SELECT `+entryColumns+` FROM ledger_entries WHERE organization_id = $1 AND idempotency_key = $2`,
			input.OrganizationID, input.IdempotencyKey))
		if err == nil {
			if !existing.matches(input) {
				return ErrIdempotencyConflict
			}
			entry = existing
			return nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if input.RequestID != nil {
			var charged, refunded int64
			if err := tx.QueryRow(ctx, `
				SELECT r.charge_micros, COALESCE((SELECT sum(amount_micros) FROM ledger_entries WHERE request_id = r.id AND kind = 'refund'), 0)::bigint
				FROM gateway_requests r WHERE r.id = $1 AND r.organization_id = $2`,
				*input.RequestID, input.OrganizationID).Scan(&charged, &refunded); err != nil {
				return notFound(err)
			}
			if input.Kind == KindRefund && refunded+input.AmountMicros > charged {
				return ErrInvalid
			}
		}
		entry, err = scanEntry(tx.QueryRow(ctx, `
			INSERT INTO ledger_entries (id, organization_id, kind, amount_micros, balance_after_micros, request_id, idempotency_key, note, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+entryColumns,
			NewID("le_"), input.OrganizationID, input.Kind, input.AmountMicros, balance+input.AmountMicros,
			input.RequestID, input.IdempotencyKey, input.Note, input.CreatedBy))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			UPDATE ledger_accounts SET balance_micros = balance_micros + $2, updated_at = now() WHERE organization_id = $1`,
			input.OrganizationID, input.AmountMicros)
		return err
	})
	return entry, translate(err)
}

func (s *Postgres) SetPrice(ctx context.Context, price Price) (Price, error) {
	if err := price.validate(); err != nil {
		return Price{}, err
	}
	if price.Currency == "" {
		price.Currency = "CNY"
	}
	if price.EffectiveFrom.IsZero() {
		price.EffectiveFrom = time.Now().UTC()
	}
	created, err := scanPrice(s.pool.QueryRow(ctx, `
		INSERT INTO model_prices (id, model_id, organization_id, currency, input_micros_per_million,
			cached_input_micros_per_million, output_micros_per_million, effective_from, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+priceColumns,
		NewID("price_"), price.ModelID, price.OrganizationID, price.Currency, price.InputMicrosPerMillion,
		price.CachedInputMicrosPerMillion, price.OutputMicrosPerMillion, price.EffectiveFrom, price.CreatedBy))
	return created, translate(err)
}

func (s *Postgres) Accounts(ctx context.Context) ([]Account, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.organization_id, o.name, a.currency, a.balance_micros, a.held_micros, a.balance_micros - a.held_micros
		FROM ledger_accounts a JOIN organizations o ON o.id = a.organization_id ORDER BY o.name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Account, error) {
		var a Account
		err := row.Scan(&a.OrganizationID, &a.OrganizationName, &a.Currency, &a.BalanceMicros, &a.HeldMicros, &a.AvailableMicros)
		return a, err
	})
}

func (s *Postgres) Entries(ctx context.Context, organizationID string, limit int) ([]Entry, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+entryColumns+` FROM ledger_entries WHERE ($1 = '' OR organization_id = $1)
		ORDER BY sequence DESC LIMIT $2`, organizationID, clampLimit(limit))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Entry, error) { return scanEntry(row) })
}

func (s *Postgres) Requests(ctx context.Context, organizationID, status string, limit int) ([]Request, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+requestColumns+` FROM gateway_requests
		WHERE ($1 = '' OR organization_id = $1) AND ($2 = '' OR status = $2)
		ORDER BY created_at DESC LIMIT $3`, organizationID, status, clampLimit(limit))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Request, error) { return scanRequest(row) })
}

func (s *Postgres) Prices(ctx context.Context) ([]Price, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+priceColumns+` FROM model_prices ORDER BY model_id, effective_from DESC LIMIT 500`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Price, error) { return scanPrice(row) })
}

const (
	priceColumns = `id, model_id, organization_id, currency, input_micros_per_million,
		cached_input_micros_per_million, output_micros_per_million, effective_from, created_by`
	entryColumns = `id, organization_id, kind, amount_micros, balance_after_micros, request_id,
		idempotency_key, note, created_by, created_at`
	requestColumns = `id, organization_id, api_key_id, model_id, price_id, stream, status, hold_micros,
		charge_micros, input_tokens, cached_input_tokens, output_tokens, reasoning_tokens, reason,
		latency_ms, first_token_ms, created_at, finished_at`
)

func scanPrice(row pgx.Row) (Price, error) {
	var p Price
	err := row.Scan(&p.ID, &p.ModelID, &p.OrganizationID, &p.Currency, &p.InputMicrosPerMillion,
		&p.CachedInputMicrosPerMillion, &p.OutputMicrosPerMillion, &p.EffectiveFrom, &p.CreatedBy)
	return p, err
}

func scanEntry(row pgx.Row) (Entry, error) {
	var e Entry
	err := row.Scan(&e.ID, &e.OrganizationID, &e.Kind, &e.AmountMicros, &e.BalanceAfterMicros, &e.RequestID,
		&e.IdempotencyKey, &e.Note, &e.CreatedBy, &e.CreatedAt)
	return e, err
}

func scanRequest(row pgx.Row) (Request, error) {
	var r Request
	err := row.Scan(&r.ID, &r.OrganizationID, &r.APIKeyID, &r.ModelID, &r.PriceID, &r.Stream, &r.Status, &r.HoldMicros,
		&r.ChargeMicros, &r.InputTokens, &r.CachedInputTokens, &r.OutputTokens, &r.ReasoningTokens, &r.Reason,
		&r.LatencyMS, &r.FirstTokenMS, &r.CreatedAt, &r.FinishedAt)
	return r, err
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func translate(err error) error {
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) {
		switch pgError.Code {
		case "23503": // foreign_key_violation: unknown organization, model or request
			return ErrNotFound
		case "23514", "22003": // check_violation, numeric_value_out_of_range
			return ErrInvalid
		}
	}
	return err
}
