package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNoSession       = errors.New("not signed in")
	ErrBadCredentials  = errors.New("wrong e-mail or password")
	ErrBadCode         = errors.New("wrong or already used code")
	ErrBadLink         = errors.New("the link is invalid, expired or already used")
	ErrTooManyAttempts = errors.New("too many attempts")
	ErrForbidden       = errors.New("not allowed")
	ErrNotFound        = errors.New("not found")
	ErrEmailTaken      = errors.New("e-mail already has an account")
)

// InputError carries a message that is safe to show to the person typing.
type InputError string

func (e InputError) Error() string { return string(e) }

type Stage string

const (
	StageEnrollMFA Stage = "enroll_mfa"
	StageVerifyMFA Stage = "verify_mfa"
	StageFull      Stage = "full"
)

// Session is a signed-in browser or a connected AI. Only StageFull may use the API.
type Session struct {
	Principal
	Stage Stage
	// Agent is set when an AI is calling. Principal is then the AI itself.
	Agent  *Agent
	digest []byte
}

const (
	SessionLifetime = 12 * time.Hour
	sessionIdle     = 2 * time.Hour
	partialLifetime = 10 * time.Minute
	linkLifetime    = 72 * time.Hour

	attemptWindow       = 15 * time.Minute
	maxPasswordAttempts = 10
	maxCodeAttempts     = 5
)

type Service struct {
	pool   *pgxpool.Pool
	key    []byte
	logger *slog.Logger
	// Each hash takes 19 MiB, so a login flood must queue instead of eating memory.
	hashing   chan struct{}
	dummyHash string
}

func Open(ctx context.Context, databaseURL string, key []byte, logger *slog.Logger) (*Service, error) {
	if len(key) != 32 {
		return nil, errors.New("the auth key must be 32 bytes")
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database URL: %w", err)
	}
	// PgBouncer transaction pooling cannot rely on connection-local prepared statements.
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	config.MaxConns = 10
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create identity pool: %w", err)
	}
	var ready bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('users') IS NOT NULL`).Scan(&ready); err != nil || !ready {
		pool.Close()
		return nil, errors.Join(errors.New("the users table is missing; run the migrations first"), err)
	}
	return &Service{pool: pool, key: key, logger: logger, hashing: make(chan struct{}, 4), dummyHash: hashPassword("no such account")}, nil
}

func (s *Service) Close() { s.pool.Close() }

type execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func record(ctx context.Context, db execer, event, outcome, actor, userID, ip string) error {
	_, err := db.Exec(ctx, `INSERT INTO auth_events (event, outcome, actor, user_id, ip) VALUES ($1, $2, $3, NULLIF($4, ''), $5)`,
		event, outcome, actor, userID, ip)
	return err
}

// note writes evidence for something that already happened or failed.
func (s *Service) note(ctx context.Context, event, outcome, actor, userID, ip string) {
	if err := record(context.WithoutCancel(ctx), s.pool, event, outcome, actor, userID, ip); err != nil {
		s.logger.Error("auth event not recorded", "event", event, "error", err)
	}
}

func (s *Service) checkPassword(ctx context.Context, encoded, password string) (bool, error) {
	select {
	case s.hashing <- struct{}{}:
		defer func() { <-s.hashing }()
		return verifyPassword(encoded, password), nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (s *Service) hash(ctx context.Context, password string) (string, error) {
	select {
	case s.hashing <- struct{}{}:
		defer func() { <-s.hashing }()
		return hashPassword(password), nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// attempt counts before checking, so parallel guesses cannot slip past the limit.
func (s *Service) attempt(ctx context.Context, subject string, limit int) error {
	var attempts int
	err := s.pool.QueryRow(ctx, `
		INSERT INTO login_attempts AS a (subject, attempts, window_started_at) VALUES ($1, 1, now())
		ON CONFLICT (subject) DO UPDATE SET
			attempts = CASE WHEN a.window_started_at < now() - make_interval(secs => $2) THEN 1 ELSE a.attempts + 1 END,
			window_started_at = CASE WHEN a.window_started_at < now() - make_interval(secs => $2) THEN now() ELSE a.window_started_at END
		RETURNING attempts`, subject, attemptWindow.Seconds()).Scan(&attempts)
	if err != nil {
		return fmt.Errorf("count attempt: %w", err)
	}
	if attempts > limit {
		return ErrTooManyAttempts
	}
	return nil
}

func (s *Service) clearAttempts(ctx context.Context, subject string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM login_attempts WHERE subject = $1`, subject)
	return err
}

func normalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

func createSession(ctx context.Context, db execer, userID string, stage Stage) (string, []byte, error) {
	lifetime := SessionLifetime
	if stage != StageFull {
		lifetime = partialLifetime
	}
	token, tokenDigest := newToken()
	_, err := db.Exec(ctx, `INSERT INTO user_sessions (token_digest, user_id, stage, expires_at) VALUES ($1, $2, $3, now() + make_interval(secs => $4))`,
		tokenDigest, userID, string(stage), lifetime.Seconds())
	return token, tokenDigest, err
}

// Login checks the password. Accounts that need a second factor get a short
// session that can do nothing except finish signing in.
func (s *Service) Login(ctx context.Context, email, password, ip string) (string, Session, error) {
	email = normalizeEmail(email)
	if len(email) > 254 || len(password) > 1024 {
		return "", Session{}, ErrBadCredentials
	}
	if err := s.attempt(ctx, "password:"+email, maxPasswordAttempts); err != nil {
		return "", Session{}, err
	}
	session := Session{Principal: Principal{Email: email}}
	var hash *string
	var confirmed bool
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.display_name, u.role, COALESCE(o.id, ''), COALESCE(o.name, ''), u.password_hash, u.totp_confirmed_at IS NOT NULL
		FROM users u LEFT JOIN organizations o ON o.id = u.organization_id
		WHERE u.email = $1 AND u.status = 'active'
		  AND (u.organization_id IS NULL OR (o.deleted_at IS NULL AND o.status <> 'suspended'))`, email).
		Scan(&session.UserID, &session.DisplayName, &session.Role, &session.OrganizationID, &session.OrganizationName, &hash, &confirmed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", Session{}, fmt.Errorf("load account: %w", err)
	}
	// An unknown account costs the same time as a known one.
	stored := s.dummyHash
	if hash != nil {
		stored = *hash
	}
	matches, err := s.checkPassword(ctx, stored, password)
	if err != nil {
		return "", Session{}, err
	}
	if !matches || hash == nil {
		s.note(ctx, "login", "failure", email, session.UserID, ip)
		return "", Session{}, ErrBadCredentials
	}

	switch {
	case confirmed:
		session.Stage = StageVerifyMFA
	case session.Role.NeedsMFA():
		session.Stage = StageEnrollMFA
	default:
		session.Stage = StageFull
	}
	var token string
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM user_sessions WHERE expires_at < now()`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM login_attempts WHERE window_started_at < now() - interval '1 day' OR subject = $1`, "password:"+email); err != nil {
			return err
		}
		if session.Stage == StageEnrollMFA {
			// A new secret per sign-in, and only one browser may be enrolling:
			// nobody can wait with a secret seen earlier.
			sealed, err := seal(s.key, newTOTPSecret(), session.UserID)
			if err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `UPDATE users SET totp_secret = $2, totp_last_step = 0 WHERE id = $1 AND totp_confirmed_at IS NULL`, session.UserID, sealed)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return ErrBadCredentials // enrolled in another browser a moment ago
			}
			if _, err := tx.Exec(ctx, `DELETE FROM user_sessions WHERE user_id = $1 AND stage = 'enroll_mfa'`, session.UserID); err != nil {
				return err
			}
		}
		var err error
		if token, session.digest, err = createSession(ctx, tx, session.UserID, session.Stage); err != nil {
			return err
		}
		if session.Stage != StageFull {
			return record(ctx, tx, "password", "success", email, session.UserID, ip)
		}
		return finishLogin(ctx, tx, session, ip)
	})
	if err != nil {
		return "", Session{}, err
	}
	return token, session, nil
}

func finishLogin(ctx context.Context, tx pgx.Tx, session Session, ip string) error {
	if _, err := tx.Exec(ctx, `UPDATE users SET last_login_at = now() WHERE id = $1`, session.UserID); err != nil {
		return err
	}
	return record(ctx, tx, "login", "success", session.Email, session.UserID, ip)
}

// Session returns the account behind a cookie. Role, status and organization
// are read every time, so a change applies to the very next request.
func (s *Service) Session(ctx context.Context, token string) (Session, error) {
	if token == "" || len(token) > 100 {
		return Session{}, ErrNoSession
	}
	session := Session{digest: digest(token)}
	var stale bool
	err := s.pool.QueryRow(ctx, `
		SELECT s.stage, s.last_seen_at < now() - interval '1 minute',
		       u.id, u.email, u.display_name, u.role, COALESCE(o.id, ''), COALESCE(o.name, '')
		FROM user_sessions s
		JOIN users u ON u.id = s.user_id AND u.status = 'active'
		LEFT JOIN organizations o ON o.id = u.organization_id
		WHERE s.token_digest = $1 AND s.expires_at > now() AND s.last_seen_at > now() - make_interval(secs => $2)
		  AND (u.organization_id IS NULL OR (o.deleted_at IS NULL AND o.status <> 'suspended'))`,
		session.digest, sessionIdle.Seconds()).
		Scan(&session.Stage, &stale, &session.UserID, &session.Email, &session.DisplayName, &session.Role, &session.OrganizationID, &session.OrganizationName)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrNoSession
	}
	if err != nil {
		return Session{}, fmt.Errorf("load session: %w", err)
	}
	if stale {
		if _, err := s.pool.Exec(ctx, `UPDATE user_sessions SET last_seen_at = now() WHERE token_digest = $1`, session.digest); err != nil {
			return Session{}, fmt.Errorf("extend session: %w", err)
		}
	}
	return session, nil
}

func (s *Service) Logout(ctx context.Context, session Session, ip string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM user_sessions WHERE token_digest = $1`, session.digest); err != nil {
		return err
	}
	s.note(ctx, "logout", "success", session.Email, session.UserID, ip)
	return nil
}

// Enrollment returns the secret to add to an authenticator app.
func (s *Service) Enrollment(ctx context.Context, session Session) (secret, uri string, err error) {
	if session.Stage != StageEnrollMFA {
		return "", "", ErrForbidden
	}
	var sealed []byte
	err = s.pool.QueryRow(ctx, `SELECT totp_secret FROM users WHERE id = $1 AND totp_confirmed_at IS NULL AND totp_secret IS NOT NULL`, session.UserID).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNoSession
	}
	if err != nil {
		return "", "", err
	}
	raw, err := open(s.key, sealed, session.UserID)
	if err != nil {
		return "", "", fmt.Errorf("open authenticator secret: %w", err)
	}
	return totpEncoding.EncodeToString(raw), totpURI(raw, session.Email), nil
}

// VerifyMFA finishes signing in and replaces the short session with a full one.
func (s *Service) VerifyMFA(ctx context.Context, session Session, code, ip string) (string, Session, error) {
	if session.Stage != StageEnrollMFA && session.Stage != StageVerifyMFA {
		return "", Session{}, ErrForbidden
	}
	subject := "mfa:" + session.UserID
	if err := s.attempt(ctx, subject, maxCodeAttempts); err != nil {
		return "", Session{}, err
	}
	var sealed []byte
	err := s.pool.QueryRow(ctx, `SELECT totp_secret FROM users WHERE id = $1 AND totp_secret IS NOT NULL AND (totp_confirmed_at IS NULL) = $2`,
		session.UserID, session.Stage == StageEnrollMFA).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", Session{}, ErrNoSession
	}
	if err != nil {
		return "", Session{}, err
	}
	secret, err := open(s.key, sealed, session.UserID)
	if err != nil {
		return "", Session{}, fmt.Errorf("open authenticator secret: %w", err)
	}
	step, ok := matchTOTP(secret, strings.ReplaceAll(strings.TrimSpace(code), " ", ""), time.Now())
	if !ok {
		s.note(ctx, "mfa", "failure", session.Email, session.UserID, ip)
		return "", Session{}, ErrBadCode
	}
	previous := session.digest
	event := "mfa"
	if session.Stage == StageEnrollMFA {
		event = "mfa_enrolled"
	}
	var token string
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The step only moves forward, so one code never works twice.
		tag, err := tx.Exec(ctx, `
			UPDATE users SET totp_last_step = $2, totp_confirmed_at = COALESCE(totp_confirmed_at, now())
			WHERE id = $1 AND totp_last_step < $2 AND totp_secret = $3`, session.UserID, step, sealed)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrBadCode
		}
		if tag, err = tx.Exec(ctx, `DELETE FROM user_sessions WHERE token_digest = $1`, previous); err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrNoSession
		}
		if _, err := tx.Exec(ctx, `DELETE FROM login_attempts WHERE subject = $1`, subject); err != nil {
			return err
		}
		session.Stage = StageFull
		if token, session.digest, err = createSession(ctx, tx, session.UserID, StageFull); err != nil {
			return err
		}
		if err := record(ctx, tx, event, "success", session.Email, session.UserID, ip); err != nil {
			return err
		}
		return finishLogin(ctx, tx, session, ip)
	})
	if err != nil {
		return "", Session{}, err
	}
	return token, session, nil
}

func checkPasswordRules(password, email string) error {
	length := utf8.RuneCountInString(password)
	if length < 12 || length > 128 {
		return InputError("Use 12 to 128 characters.")
	}
	distinct := map[rune]bool{}
	for _, char := range password {
		distinct[char] = true
	}
	if len(distinct) < 5 || strings.Contains(strings.ToLower(password), email) {
		return InputError("This password is too easy to guess.")
	}
	return nil
}

// SetPassword uses a one-time link. It does not sign in: the person logs in
// with the new password and passes the second factor as usual.
func (s *Service) SetPassword(ctx context.Context, link, password, ip string) error {
	var userID, email string
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.email FROM user_password_links l JOIN users u ON u.id = l.user_id
		WHERE l.token_digest = $1 AND l.expires_at > now() AND u.status = 'active'`, digest(link)).Scan(&userID, &email)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrBadLink
	}
	if err != nil {
		return err
	}
	if err := checkPasswordRules(password, email); err != nil {
		return err
	}
	hash, err := s.hash(ctx, password)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM user_password_links WHERE token_digest = $1 AND expires_at > now()`, digest(link))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrBadLink
		}
		return storePassword(ctx, tx, userID, email, hash, nil, "password_set", ip)
	})
}

func (s *Service) ChangePassword(ctx context.Context, session Session, current, next, ip string) error {
	subject := "password:" + session.Email
	if err := s.attempt(ctx, subject, maxPasswordAttempts); err != nil {
		return err
	}
	var stored string
	if err := s.pool.QueryRow(ctx, `SELECT COALESCE(password_hash, '') FROM users WHERE id = $1`, session.UserID).Scan(&stored); err != nil {
		return err
	}
	matches, err := s.checkPassword(ctx, stored, current)
	if err != nil {
		return err
	}
	if !matches {
		s.note(ctx, "password_changed", "failure", session.Email, session.UserID, ip)
		return ErrBadCredentials
	}
	if err := s.clearAttempts(ctx, subject); err != nil {
		return err
	}
	if err := checkPasswordRules(next, session.Email); err != nil {
		return err
	}
	hash, err := s.hash(ctx, next)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return storePassword(ctx, tx, session.UserID, session.Email, hash, session.digest, "password_changed", ip)
	})
}

// storePassword signs out every browser except keep, and every connected AI.
func storePassword(ctx context.Context, tx pgx.Tx, userID, email, hash string, keep []byte, event, ip string) error {
	if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE id = $1`, userID, hash); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM user_sessions WHERE user_id = $1 AND token_digest <> $2`, userID, append([]byte{}, keep...)); err != nil {
		return err
	}
	if err := revokeAgentsOf(ctx, tx, userID, email); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM login_attempts WHERE subject = $1`, "password:"+email); err != nil {
		return err
	}
	return record(ctx, tx, event, "success", email, userID, ip)
}
