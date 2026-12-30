package identity

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/topoai/aethergate/internal/ledger"
)

type User struct {
	ID               string     `json:"id"`
	Email            string     `json:"email"`
	DisplayName      string     `json:"displayName"`
	Role             Role       `json:"role"`
	OrganizationID   string     `json:"organizationId"`
	OrganizationName string     `json:"organizationName"`
	Status           string     `json:"status"`    // invited, active or disabled
	NeedsLink        bool       `json:"needsLink"` // no password and no link that still works
	MFA              bool       `json:"mfa"`
	LastLoginAt      *time.Time `json:"lastLoginAt"`
	CreatedAt        time.Time  `json:"createdAt"`
}

type CreateUserInput struct {
	Email          string `json:"email"`
	DisplayName    string `json:"displayName"`
	Role           Role   `json:"role"`
	OrganizationID string `json:"organizationId"`

	// WithoutLink leaves the password link to a person. An AI that got one
	// could sign in as somebody who may approve its own requests.
	WithoutLink bool `json:"-"`
}

const userColumns = `
	SELECT u.id, u.email, u.display_name, u.role, COALESCE(u.organization_id, ''), COALESCE(o.name, ''),
	       CASE WHEN u.status = 'active' AND u.password_hash IS NULL THEN 'invited' ELSE u.status END,
	       u.status = 'active' AND u.password_hash IS NULL AND NOT EXISTS (SELECT 1 FROM user_password_links l WHERE l.user_id = u.id AND l.expires_at > now()),
	       u.totp_confirmed_at IS NOT NULL, u.last_login_at, u.created_at
	FROM users u LEFT JOIN organizations o ON o.id = u.organization_id `

func scanUser(row pgx.CollectableRow) (User, error) {
	var user User
	err := row.Scan(&user.ID, &user.Email, &user.DisplayName, &user.Role, &user.OrganizationID, &user.OrganizationName,
		&user.Status, &user.NeedsLink, &user.MFA, &user.LastLoginAt, &user.CreatedAt)
	return user, err
}

// Users lists accounts. A customer always gets their own organization, whatever
// organizationID says.
func (s *Service) Users(ctx context.Context, actor Principal, organizationID string) ([]User, error) {
	if !actor.Can(UsersManage) {
		return nil, ErrForbidden
	}
	if actor.Role.IsCustomer() {
		organizationID = actor.OrganizationID
	}
	rows, err := s.pool.Query(ctx, userColumns+`WHERE ($1 = '' OR u.organization_id = $1) ORDER BY u.created_at DESC, u.id`, organizationID)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	return pgx.CollectRows(rows, scanUser)
}

// CreateUser returns the account and the secret of its one-time password link,
// unless input.WithoutLink.
func (s *Service) CreateUser(ctx context.Context, actor Principal, input CreateUserInput, ip string) (User, string, error) {
	if actor.Role.IsCustomer() && input.OrganizationID == "" {
		input.OrganizationID = actor.OrganizationID
	}
	if !input.Role.Valid() {
		return User{}, "", InputError("Choose a role.")
	}
	if !actor.mayManage(input.Role, input.OrganizationID) {
		return User{}, "", ErrForbidden
	}
	if input.Role.IsCustomer() != (input.OrganizationID != "") {
		return User{}, "", InputError("Customer roles need an organization; staff roles must not have one.")
	}
	email := normalizeEmail(input.Email)
	if parsed, err := mail.ParseAddress(email); err != nil || parsed.Address != email || len(email) > 254 {
		return User{}, "", InputError("Enter a valid e-mail address.")
	}
	name := strings.TrimSpace(input.DisplayName)
	if name == "" {
		name, _, _ = strings.Cut(email, "@")
	}
	if utf8.RuneCountInString(name) > 100 {
		return User{}, "", InputError("The name is too long.")
	}
	id := ledger.NewID("user_")
	var link string
	var user User
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO users (id, email, display_name, role, organization_id, created_by) VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6)`,
			id, email, name, string(input.Role), input.OrganizationID, actor.Email); err != nil {
			return err
		}
		var err error
		if !input.WithoutLink {
			if link, err = createLink(ctx, tx, id); err != nil {
				return err
			}
		}
		if err := record(ctx, tx, "user_created", "success", actor.Email, id, ip); err != nil {
			return err
		}
		user, err = loadUser(ctx, tx, id)
		return err
	})
	var violation *pgconn.PgError
	if errors.As(err, &violation) {
		switch violation.Code {
		case "23505":
			return User{}, "", ErrEmailTaken
		case "23503":
			return User{}, "", InputError("The organization does not exist.")
		}
	}
	return user, link, err
}

func loadUser(ctx context.Context, tx pgx.Tx, id string) (User, error) {
	rows, err := tx.Query(ctx, userColumns+`WHERE u.id = $1`, id)
	if err != nil {
		return User{}, err
	}
	user, err := pgx.CollectExactlyOneRow(rows, scanUser)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return user, err
}

func createLink(ctx context.Context, tx pgx.Tx, userID string) (string, error) {
	link, linkDigest := newToken()
	_, err := tx.Exec(ctx, `
		INSERT INTO user_password_links (user_id, token_digest, expires_at) VALUES ($1, $2, now() + make_interval(secs => $3))
		ON CONFLICT (user_id) DO UPDATE SET token_digest = excluded.token_digest, expires_at = excluded.expires_at`,
		userID, linkDigest, linkLifetime.Seconds())
	return link, err
}

// change applies one administrative action to another person's account, signs
// that person out everywhere and disconnects their AI tools.
func (s *Service) change(ctx context.Context, actor Principal, userID, event, ip string, apply func(pgx.Tx, User) error) (User, error) {
	var user User
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, userID); err != nil {
			return err
		}
		target, err := loadUser(ctx, tx, userID)
		if err != nil {
			return err
		}
		if !actor.mayManage(target.Role, target.OrganizationID) {
			return ErrNotFound // do not reveal other customers' accounts
		}
		// Nobody locks themselves out, so at least one administrator remains.
		if target.ID == actor.UserID {
			return InputError("Ask another administrator to change your own account.")
		}
		if err := apply(tx, target); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM user_sessions WHERE user_id = $1`, userID); err != nil {
			return err
		}
		if err := revokeAgentsOf(ctx, tx, userID, actor.Email); err != nil {
			return err
		}
		if err := record(ctx, tx, event, "success", actor.Email, userID, ip); err != nil {
			return err
		}
		user, err = loadUser(ctx, tx, userID)
		return err
	})
	return user, err
}

func (s *Service) SetDisabled(ctx context.Context, actor Principal, userID string, disabled bool, ip string) (User, error) {
	status, event := "active", "user_enabled"
	if disabled {
		status, event = "disabled", "user_disabled"
	}
	return s.change(ctx, actor, userID, event, ip, func(tx pgx.Tx, _ User) error {
		if _, err := tx.Exec(ctx, `UPDATE users SET status = $2 WHERE id = $1`, userID, status); err != nil {
			return err
		}
		if !disabled {
			return nil
		}
		_, err := tx.Exec(ctx, `DELETE FROM user_password_links WHERE user_id = $1`, userID)
		return err
	})
}

// SetRole moves a person between roles of the same side. Turning a customer
// into staff, or the reverse, needs a new account.
func (s *Service) SetRole(ctx context.Context, actor Principal, userID string, role Role, ip string) (User, error) {
	return s.change(ctx, actor, userID, "role_changed", ip, func(tx pgx.Tx, target User) error {
		if !role.Valid() || role.IsCustomer() != target.Role.IsCustomer() {
			return InputError("This account cannot get that role.")
		}
		_, err := tx.Exec(ctx, `UPDATE users SET role = $2 WHERE id = $1`, userID, string(role))
		return err
	})
}

// ResetPassword makes the old password useless at once and returns a new link.
func (s *Service) ResetPassword(ctx context.Context, actor Principal, userID, ip string) (User, string, error) {
	var link string
	user, err := s.change(ctx, actor, userID, "password_reset", ip, func(tx pgx.Tx, target User) error {
		if target.Status == "disabled" {
			return InputError("Enable the account first.")
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = NULL WHERE id = $1`, userID); err != nil {
			return err
		}
		var err error
		link, err = createLink(ctx, tx, userID)
		return err
	})
	return user, link, err
}

// ResetMFA is for a lost phone. The person enrolls again at the next sign-in.
func (s *Service) ResetMFA(ctx context.Context, actor Principal, userID, ip string) (User, error) {
	return s.change(ctx, actor, userID, "mfa_reset", ip, func(tx pgx.Tx, _ User) error {
		if _, err := tx.Exec(ctx, `UPDATE users SET totp_secret = NULL, totp_confirmed_at = NULL, totp_last_step = 0 WHERE id = $1`, userID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM login_attempts WHERE subject = $1`, "mfa:"+userID)
		return err
	})
}
