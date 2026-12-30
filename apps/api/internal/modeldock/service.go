// Package modeldock connects the platform to ModelDock, the one outside system
// that may answer customer requests. It stores ModelDock's address and key,
// hands them to LiteLLM, which forwards the requests, and keeps the list of
// ModelDock models that are for sale.
package modeldock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/topoai/aethergate/apps/api/internal/platform"
	"github.com/topoai/aethergate/internal/ledger"
	"github.com/topoai/aethergate/internal/litellm"
)

var (
	ErrNotConnected = errors.New("ModelDock is not connected")
	ErrNotFound     = errors.New("no such ModelDock model is for sale")
	// ErrOwnEngine protects customers of a self-hosted model: their requests
	// must not start leaving our servers because somebody reused its name.
	ErrOwnEngine = errors.New("the model runs on our own engine")
)

// InputError carries a message that is safe to show to the person typing.
type InputError string

func (e InputError) Error() string { return string(e) }

// Connection never contains the key, only when it was saved.
type Connection struct {
	BaseURL    string    `json:"baseUrl"`
	Enabled    bool      `json:"enabled"`
	KeySavedAt time.Time `json:"keySavedAt"`
	LastCheck  Check     `json:"lastCheck"`
	UpdatedBy  string    `json:"updatedBy"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// Check is the result of asking ModelDock for its models.
type Check struct {
	OK         bool      `json:"ok"`
	Problem    Problem   `json:"problem"`
	Message    string    `json:"message"`
	LatencyMS  int64     `json:"latencyMs"`
	ModelCount int       `json:"modelCount"`
	CheckedAt  time.Time `json:"checkedAt"`
}

// Model is a ModelDock model that customers can buy under the name in ID.
type Model struct {
	ID              string `json:"id"`
	Name            string `json:"name"` // ModelDock's own name for it
	Provider        string `json:"provider"`
	ContextWindow   int64  `json:"contextWindow"`
	MaxOutputTokens int64  `json:"maxOutputTokens"`
}

type Service struct {
	pool      *pgxpool.Pool
	protector platform.SecretProtector
	client    *litellm.Client
	engine    *litellm.Engine // nil when LiteLLM is not configured, which forward notices first
	logger    *slog.Logger
}

func Open(ctx context.Context, databaseURL string, protector platform.SecretProtector, litellmURL, litellmKey string, logger *slog.Logger) (*Service, error) {
	// Without LiteLLM the rest of the API still works, and saving says why not.
	client, err := litellm.New(litellmURL, litellmKey, 5*time.Second)
	if err != nil {
		logger.Warn("LiteLLM is not configured", "error", err)
		client = &litellm.Client{}
	}
	engine, _ := litellm.NewEngine(litellmURL, litellmKey)
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, errors.New("database URL is invalid") // the parse error can echo the password
	}
	// PgBouncer transaction pooling cannot keep prepared statements.
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create ModelDock pool: %w", err)
	}
	var ready bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('modeldock_connection') IS NOT NULL`).Scan(&ready); err != nil || !ready {
		pool.Close()
		return nil, errors.Join(errors.New("the modeldock_connection table is missing; run the migrations first"), err)
	}
	return &Service{pool: pool, protector: protector, client: client, engine: engine, logger: logger}, nil
}

func (s *Service) Close() { s.pool.Close() }

type querier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func load(ctx context.Context, db querier) (Connection, []byte, error) {
	var c Connection
	var sealed []byte
	err := db.QueryRow(ctx, `
		SELECT base_url, sealed_key, key_saved_at, enabled, checked_at, check_problem, check_latency_ms, model_count, updated_by, updated_at
		FROM modeldock_connection`).Scan(&c.BaseURL, &sealed, &c.KeySavedAt, &c.Enabled, &c.LastCheck.CheckedAt,
		&c.LastCheck.Problem, &c.LastCheck.LatencyMS, &c.LastCheck.ModelCount, &c.UpdatedBy, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Connection{}, nil, ErrNotConnected
	}
	c.LastCheck.OK, c.LastCheck.Message = c.LastCheck.Problem == "", c.LastCheck.Problem.Error()
	return c, sealed, err
}

func (s *Service) Connection(ctx context.Context) (Connection, error) {
	connection, _, err := load(ctx, s.pool)
	return connection, err
}

// additional ties the encrypted key to its address: with another address in the
// database it can no longer be decrypted, so it cannot be sent elsewhere.
func additional(baseURL string) []byte { return []byte("modeldock|" + baseURL) }

func (s *Service) open(baseURL string, sealed []byte) (string, error) {
	var secret platform.EncryptedSecret
	if err := json.Unmarshal(sealed, &secret); err != nil {
		return "", KeyUnreadable
	}
	key, err := s.protector.Unprotect(secret, additional(baseURL))
	if err != nil {
		s.logger.Error("the ModelDock key cannot be decrypted", "error", err)
		return "", KeyUnreadable
	}
	return string(key), nil
}

// forward puts the settings into LiteLLM, which sends the customers' requests.
func (s *Service) forward(ctx context.Context, baseURL, key string) error {
	err := s.client.SetModelDock(ctx, baseURL, key)
	if errors.Is(err, litellm.ErrNotConfigured) {
		return LiteLLMMissing
	}
	if err != nil {
		s.logger.Error("LiteLLM did not take the ModelDock settings", "error", err)
		return LiteLLMFailed
	}
	return nil
}

// exclusive keeps changes in order, also across several API servers: LiteLLM
// must never end up with an older key than the database.
func (s *Service) exclusive(ctx context.Context, change func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7214039004)`); err != nil {
			return err
		}
		return change(tx)
	})
}

// Save checks the address and key and starts using them. When anything fails
// the previous connection stays as it was. The key has to be entered every
// time: a kept key would otherwise be sent to whatever address is typed in.
func (s *Service) Save(ctx context.Context, address, key, actor string) (Connection, error) {
	baseURL, err := normalizeAddress(address)
	if err != nil {
		return Connection{}, err
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return Connection{}, InputError("Enter ModelDock's key.")
	}
	if len(key) > 4096 || strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return Connection{}, InputError("This does not look like a key: it contains spaces or unusual characters.")
	}
	secret, err := s.protector.Protect([]byte(key), additional(baseURL))
	if err != nil {
		s.logger.Error("the ModelDock key cannot be encrypted", "error", err)
		return Connection{}, VaultMissing
	}
	sealed, err := json.Marshal(secret)
	if err != nil {
		return Connection{}, err
	}
	_, check := ask(ctx, baseURL, key)
	if !check.OK {
		return Connection{}, check.Problem
	}
	var saved Connection
	err = s.exclusive(ctx, func(tx pgx.Tx) error {
		if err := s.forward(ctx, baseURL, key); err != nil {
			return err
		}
		// A new connection is on. A changed one stays on or off as it was.
		if _, err := tx.Exec(ctx, `
			INSERT INTO modeldock_connection (base_url, sealed_key, key_saved_at, enabled, checked_at, check_problem, check_latency_ms, model_count, updated_by)
			VALUES ($1, $2::jsonb, now(), true, $3, '', $4, $5, $6)
			ON CONFLICT (id) DO UPDATE SET base_url = EXCLUDED.base_url, sealed_key = EXCLUDED.sealed_key, key_saved_at = EXCLUDED.key_saved_at,
				checked_at = EXCLUDED.checked_at, check_problem = EXCLUDED.check_problem, check_latency_ms = EXCLUDED.check_latency_ms,
				model_count = EXCLUDED.model_count, updated_by = EXCLUDED.updated_by, updated_at = now()`,
			baseURL, string(sealed), check.CheckedAt, check.LatencyMS, check.ModelCount, actor); err != nil {
			return err
		}
		saved, _, err = load(ctx, tx)
		return err
	})
	if err != nil {
		return Connection{}, err
	}
	s.logger.Info("ModelDock connection saved", "address", baseURL, "actor", actor)
	return saved, nil
}

// Test asks ModelDock again with the saved key. It also repeats the settings to
// LiteLLM, which repairs a LiteLLM database that was reset or restored.
func (s *Service) Test(ctx context.Context) (Connection, error) {
	var tested Connection
	err := s.exclusive(ctx, func(tx pgx.Tx) error {
		connection, sealed, err := load(ctx, tx)
		if err != nil {
			return err
		}
		check := Check{CheckedAt: time.Now()}
		key, err := s.open(connection.BaseURL, sealed)
		if err == nil {
			if _, check = ask(ctx, connection.BaseURL, key); check.OK {
				err = s.forward(ctx, connection.BaseURL, key)
			}
		}
		if err != nil && !errors.As(err, &check.Problem) {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE modeldock_connection SET checked_at = $1, check_problem = $2, check_latency_ms = $3, model_count = $4`,
			check.CheckedAt, string(check.Problem), check.LatencyMS, check.ModelCount); err != nil {
			return err
		}
		tested, _, err = load(ctx, tx)
		return err
	})
	return tested, err
}

// SetEnabled starts or stops all ModelDock models. Stopping depends on nothing
// but the database, so it also works while ModelDock or LiteLLM is down.
func (s *Service) SetEnabled(ctx context.Context, enabled bool, actor string) (Connection, error) {
	if enabled {
		if tested, err := s.Test(ctx); err != nil {
			return Connection{}, err
		} else if !tested.LastCheck.OK {
			return Connection{}, tested.LastCheck.Problem
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE modeldock_connection SET enabled = $1, updated_by = $2, updated_at = now()`, enabled, actor); err != nil {
		return Connection{}, err
	}
	connection, err := s.Connection(ctx)
	if err == nil {
		s.logger.Info("ModelDock switched", "enabled", enabled, "actor", actor)
	}
	return connection, err
}

// Offered asks ModelDock which models the key may use.
func (s *Service) Offered(ctx context.Context) ([]Offer, error) {
	connection, key, err := s.credentials(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	offers, check := ask(ctx, connection.BaseURL, key)
	if !check.OK {
		return nil, check.Problem
	}
	return offers, nil
}

func (s *Service) credentials(ctx context.Context, db querier) (Connection, string, error) {
	connection, sealed, err := load(ctx, db)
	if err != nil {
		return Connection{}, "", err
	}
	key, err := s.open(connection.BaseURL, sealed)
	return connection, key, err
}

const selectModels = `SELECT id, modeldock_model, provider, context_window, max_output_tokens FROM models
	WHERE modeldock_model IS NOT NULL AND status IN ('active', 'preview')`

func scanModel(row pgx.CollectableRow) (Model, error) {
	var m Model
	err := row.Scan(&m.ID, &m.Name, &m.Provider, &m.ContextWindow, &m.MaxOutputTokens)
	return m, err
}

// Models lists the ModelDock models that are for sale.
func (s *Service) Models(ctx context.Context) ([]Model, error) {
	rows, err := s.pool.Query(ctx, selectModels+` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanModel)
}

func (s *Service) model(ctx context.Context, id string) (Model, error) {
	rows, err := s.pool.Query(ctx, selectModels+` AND id = $1`, id)
	if err != nil {
		return Model{}, err
	}
	model, err := pgx.CollectExactlyOneRow(rows, scanModel)
	if errors.Is(err, pgx.ErrNoRows) {
		return Model{}, ErrNotFound
	}
	return model, err
}

// SetModel puts a model up for sale or changes it. move confirms that a model of
// this name was for sale without ModelDock so far and shall run there instead.
// A model that never had a price needs no confirmation: nobody could use it.
func (s *Service) SetModel(ctx context.Context, model Model, move bool, actor string) (Model, error) {
	model.ID, model.Name, model.Provider = strings.TrimSpace(model.ID), strings.TrimSpace(model.Name), strings.TrimSpace(model.Provider)
	for _, value := range []string{model.ID, model.Name, model.Provider} {
		if value == "" || len(value) > 200 || strings.ContainsFunc(value, unicode.IsControl) {
			return Model{}, InputError("Enter ModelDock's model, the name customers use and the maker, each with at most 200 characters.")
		}
	}
	if strings.ContainsFunc(model.ID, unicode.IsSpace) {
		return Model{}, InputError("The name customers use must not contain spaces.")
	}
	if model.MaxOutputTokens < 1 || model.MaxOutputTokens > model.ContextWindow || model.ContextWindow > 100_000_000 {
		return Model{}, InputError("The output limit must be at least 1 token and fit into the context window.")
	}
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO models (id, provider, display_name, status, context_window, max_output_tokens, modeldock_model)
		VALUES ($1, $2, $1, 'active', $3, $4, $5)
		ON CONFLICT (id) DO UPDATE SET provider = EXCLUDED.provider, status = 'active', context_window = EXCLUDED.context_window,
			max_output_tokens = EXCLUDED.max_output_tokens, modeldock_model = EXCLUDED.modeldock_model, updated_at = now()
		WHERE $6 OR models.modeldock_model IS NOT NULL OR NOT EXISTS (SELECT 1 FROM model_prices WHERE model_id = models.id)`,
		model.ID, model.Provider, model.ContextWindow, model.MaxOutputTokens, model.Name, move)
	if err != nil {
		return Model{}, err
	}
	if tag.RowsAffected() == 0 {
		return Model{}, ErrOwnEngine
	}
	s.logger.Info("ModelDock model for sale", "model", model.ID, "modeldock_model", model.Name, "moved", move, "actor", actor)
	return model, nil
}

// RemoveModel stops selling a model. Its history and prices stay, and the name
// is free for our own engine: activating it on the Models page runs it there.
func (s *Service) RemoveModel(ctx context.Context, id, actor string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE models SET status = 'disabled', modeldock_model = NULL, updated_at = now()
		WHERE id = $1 AND modeldock_model IS NOT NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	s.logger.Info("ModelDock model removed", "model", id, "actor", actor)
	return nil
}

// ModelTest is the result of two small real requests.
type ModelTest struct {
	OK        bool   `json:"ok"`
	Message   string `json:"message"`
	LatencyMS int64  `json:"latencyMs"`
	// ReportsUsage is false when streamed answers come without token counts.
	// LiteLLM then silently bills its own estimate.
	ReportsUsage bool `json:"reportsUsage"`
}

// Twice this and the settings for LiteLLM fit into the server's 30 seconds.
const testTimeout = 12 * time.Second

// TestModel sends one request the way a customer's request goes, through
// LiteLLM, and one streamed request straight to ModelDock, because behind
// LiteLLM a missing token count cannot be noticed.
func (s *Service) TestModel(ctx context.Context, id string) (ModelTest, error) {
	model, err := s.model(ctx, id)
	if err != nil {
		return ModelTest{}, err
	}
	var connection Connection
	var key string
	// Without its entry LiteLLM would reject the request, and it would look as
	// if ModelDock had.
	if err := s.exclusive(ctx, func(tx pgx.Tx) (err error) {
		if connection, key, err = s.credentials(ctx, tx); err != nil {
			return err
		}
		return s.forward(ctx, connection.BaseURL, key)
	}); err != nil {
		return ModelTest{}, err
	}
	// The edge also sends the model's limit when the customer names none.
	limit, _ := json.Marshal(model.MaxOutputTokens)
	fields := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":"Reply with the word OK."}]`), "max_tokens": limit}
	started := time.Now()
	bounded, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	_, _, err = s.engine.Complete(bounded, litellm.Call{RequestID: ledger.NewID("test_"), Model: model.ID, ModelDock: model.Name, Fields: fields})
	result := ModelTest{LatencyMS: time.Since(started).Milliseconds()}
	if err != nil {
		var failure *litellm.CallError
		if !errors.As(err, &failure) || failure.Status == 0 {
			return ModelTest{}, LiteLLMFailed
		}
		result.Message = explain(failure.Status)
		return result, nil
	}
	reported, failure := streamsUsage(ctx, connection.BaseURL, key, model.Name, fields)
	switch {
	case failure != "":
		result.Message = "Plain answers work, but streamed answers fail. " + failure
	case !reported:
		result.OK, result.Message = true, "The model answers, but its streamed answers carry no token counts. Customers would be billed by an estimate. Have ModelDock send usage in the last chunk before you sell this model."
	default:
		result.OK, result.ReportsUsage, result.Message = true, true, "The model answers and reports its token counts."
	}
	return result, nil
}
