BEGIN;

-- One login account per person. Staff accounts belong to no organization;
-- customer accounts belong to exactly one, and the API only ever shows them
-- that organization's data.
CREATE TABLE users (
    id text PRIMARY KEY,
    email text NOT NULL CHECK (email = lower(btrim(email)) AND length(email) BETWEEN 3 AND 254),
    display_name text NOT NULL CHECK (length(btrim(display_name)) BETWEEN 1 AND 100),
    role text NOT NULL CHECK (role IN ('platform_admin', 'finance', 'customer_admin', 'customer_member')),
    organization_id text REFERENCES organizations(id) ON DELETE RESTRICT,
    status text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    password_hash text, -- NULL until the person opens their set-password link
    totp_secret bytea,  -- encrypted with AETHERGATE_AUTH_KEY
    totp_confirmed_at timestamptz,
    totp_last_step bigint NOT NULL DEFAULT 0, -- a code works once
    last_login_at timestamptz,
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((role IN ('customer_admin', 'customer_member')) = (organization_id IS NOT NULL)),
    CHECK (totp_confirmed_at IS NULL OR totp_secret IS NOT NULL)
);

CREATE UNIQUE INDEX users_email_unique ON users (email);
CREATE INDEX users_organization_idx ON users (organization_id, created_at DESC);

-- Tokens are random and stored only as SHA-256 digests.
CREATE TABLE user_sessions (
    token_digest bytea PRIMARY KEY CHECK (octet_length(token_digest) = 32),
    user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    stage text NOT NULL CHECK (stage IN ('enroll_mfa', 'verify_mfa', 'full')),
    created_at timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);

CREATE INDEX user_sessions_user_idx ON user_sessions (user_id);
CREATE INDEX user_sessions_expiry_idx ON user_sessions (expires_at);

CREATE TABLE user_password_links (
    user_id text PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    token_digest bytea NOT NULL UNIQUE CHECK (octet_length(token_digest) = 32),
    expires_at timestamptz NOT NULL
);

-- Counts attempts for any e-mail, known or not, so that the answer never tells
-- whether an account exists.
CREATE TABLE login_attempts (
    subject text PRIMARY KEY,
    attempts integer NOT NULL,
    window_started_at timestamptz NOT NULL
);

CREATE TABLE auth_events (
    sequence bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event text NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('success', 'failure')),
    actor text NOT NULL,
    user_id text, -- no foreign key: the record outlives the account
    ip text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX auth_events_user_idx ON auth_events (user_id, sequence DESC);

CREATE TRIGGER auth_events_immutable
    BEFORE UPDATE OR DELETE ON auth_events
    FOR EACH ROW EXECUTE FUNCTION prevent_ledger_mutation();
CREATE TRIGGER users_set_updated_at
    BEFORE UPDATE ON users
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

COMMENT ON TABLE members IS 'Replaced by users in migration 3. Kept so that no existing row is lost.';
COMMENT ON TABLE roles IS 'Replaced by the roles in apps/api/internal/identity. Kept so that no existing row is lost.';
COMMENT ON TABLE role_bindings IS 'Replaced by users.role in migration 3. Kept so that no existing row is lost.';

INSERT INTO schema_migrations (version) VALUES (3) ON CONFLICT (version) DO NOTHING;

COMMIT;
