BEGIN;

-- One credential per AI tool that somebody connected. It acts for its owner in
-- a single organization, and stops when it expires, when it is revoked or when
-- the owner loses their own access. Only the SHA-256 digest is stored.
CREATE TABLE agent_tokens (
    id text PRIMARY KEY,
    token_digest bytea NOT NULL UNIQUE CHECK (octet_length(token_digest) = 32),
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 60),
    user_code text UNIQUE, -- typed by the person who approves the login, then cleared
    requested_from text NOT NULL DEFAULT '', -- IP address
    owner_id text REFERENCES users(id) ON DELETE RESTRICT,
    -- NULL: the AI imports a new organization, see organizations.created_by_agent.
    organization_id text REFERENCES organizations(id) ON DELETE RESTRICT,
    created_at timestamptz NOT NULL DEFAULT now(),
    approved_at timestamptz,
    expires_at timestamptz NOT NULL, -- of the login first, of the credential once approved
    last_used_at timestamptz,
    revoked_at timestamptz,
    revoked_by text,
    CHECK ((owner_id IS NULL) = (approved_at IS NULL)),
    CHECK ((user_code IS NULL) = (approved_at IS NOT NULL))
);

CREATE INDEX agent_tokens_owner_idx ON agent_tokens (owner_id);
CREATE INDEX agent_tokens_waiting_idx ON agent_tokens (expires_at) WHERE approved_at IS NULL;

-- UNIQUE: one credential imports one organization, whatever the AI repeats.
ALTER TABLE organizations
    ADD COLUMN created_by_agent text UNIQUE REFERENCES agent_tokens(id) ON DELETE RESTRICT;

-- False while an AI has created the key and nobody has collected its secret.
ALTER TABLE api_keys
    ADD COLUMN secret_issued boolean NOT NULL DEFAULT true;

-- Risky changes that an AI asked for. The stored HTTP request is what a person
-- reads, and exactly that request runs, with their rights, when they approve.
CREATE TABLE agent_requests (
    id text PRIMARY KEY,
    agent_id text NOT NULL REFERENCES agent_tokens(id) ON DELETE RESTRICT,
    organization_id text NOT NULL REFERENCES organizations(id) ON DELETE RESTRICT,
    operation text NOT NULL,
    method text NOT NULL,
    path text NOT NULL,
    body text NOT NULL,
    summary text NOT NULL, -- written by the API from the stored request
    reason text NOT NULL CHECK (length(btrim(reason)) BETWEEN 1 AND 500), -- written by the AI
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'running', 'done', 'failed', 'rejected')),
    result text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    decided_at timestamptz,
    decided_by text,
    CHECK ((status = 'pending') = (decided_at IS NULL)),
    CHECK ((decided_at IS NULL) = (decided_by IS NULL))
);

CREATE INDEX agent_requests_organization_idx ON agent_requests (organization_id, created_at DESC);
CREATE INDEX agent_requests_agent_idx ON agent_requests (agent_id, created_at DESC);

INSERT INTO schema_migrations (version) VALUES (5) ON CONFLICT (version) DO NOTHING;

COMMIT;
