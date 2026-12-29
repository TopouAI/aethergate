BEGIN;

-- Money is stored as integer micros (1 currency unit = 1,000,000 micros).
-- ledger_entries is the source of truth. ledger_accounts caches its sum so that
-- a reservation can lock one row and decide without scanning history.

CREATE TABLE ledger_accounts (
    organization_id text PRIMARY KEY REFERENCES organizations(id) ON DELETE RESTRICT,
    currency text NOT NULL DEFAULT 'CNY' CHECK (currency ~ '^[A-Z]{3}$'),
    balance_micros bigint NOT NULL DEFAULT 0,
    held_micros bigint NOT NULL DEFAULT 0 CHECK (held_micros >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE model_prices (
    id text PRIMARY KEY,
    model_id text NOT NULL REFERENCES models(id) ON DELETE RESTRICT,
    organization_id text REFERENCES organizations(id) ON DELETE RESTRICT,
    currency text NOT NULL DEFAULT 'CNY' CHECK (currency ~ '^[A-Z]{3}$'),
    input_micros_per_million bigint NOT NULL CHECK (input_micros_per_million >= 0),
    cached_input_micros_per_million bigint NOT NULL CHECK (cached_input_micros_per_million >= 0),
    output_micros_per_million bigint NOT NULL CHECK (output_micros_per_million >= 0),
    effective_from timestamptz NOT NULL DEFAULT now(),
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX model_prices_lookup_idx
    ON model_prices (model_id, organization_id, effective_from DESC);

CREATE TABLE gateway_requests (
    id text PRIMARY KEY,
    organization_id text NOT NULL REFERENCES ledger_accounts(organization_id) ON DELETE RESTRICT,
    api_key_id text NOT NULL REFERENCES api_keys(id) ON DELETE RESTRICT,
    model_id text NOT NULL REFERENCES models(id) ON DELETE RESTRICT,
    price_id text NOT NULL REFERENCES model_prices(id) ON DELETE RESTRICT,
    stream boolean NOT NULL DEFAULT false,
    status text NOT NULL DEFAULT 'reserved'
        CHECK (status IN ('reserved', 'settled', 'released', 'needs_review')),
    hold_micros bigint NOT NULL CHECK (hold_micros >= 0),
    charge_micros bigint NOT NULL DEFAULT 0 CHECK (charge_micros >= 0),
    input_tokens bigint NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    cached_input_tokens bigint NOT NULL DEFAULT 0 CHECK (cached_input_tokens >= 0),
    output_tokens bigint NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    reasoning_tokens bigint NOT NULL DEFAULT 0 CHECK (reasoning_tokens >= 0),
    reason text NOT NULL DEFAULT '',
    latency_ms bigint NOT NULL DEFAULT 0,
    first_token_ms bigint NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    finished_at timestamptz
);

CREATE INDEX gateway_requests_org_created_idx ON gateway_requests (organization_id, created_at DESC);
CREATE INDEX gateway_requests_key_created_idx ON gateway_requests (api_key_id, created_at DESC);
CREATE INDEX gateway_requests_open_idx ON gateway_requests (expires_at) WHERE status = 'reserved';
CREATE INDEX gateway_requests_review_idx ON gateway_requests (created_at) WHERE status = 'needs_review';

CREATE TABLE ledger_entries (
    sequence bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    id text NOT NULL UNIQUE,
    organization_id text NOT NULL REFERENCES ledger_accounts(organization_id) ON DELETE RESTRICT,
    kind text NOT NULL CHECK (kind IN ('topup', 'charge', 'refund', 'adjustment')),
    amount_micros bigint NOT NULL CHECK (amount_micros <> 0),
    balance_after_micros bigint NOT NULL,
    request_id text REFERENCES gateway_requests(id) ON DELETE RESTRICT,
    idempotency_key text NOT NULL,
    note text NOT NULL DEFAULT '',
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK (kind <> 'topup' OR amount_micros > 0),
    CHECK (kind <> 'refund' OR amount_micros > 0),
    CHECK (kind <> 'charge' OR (amount_micros < 0 AND request_id IS NOT NULL)),
    UNIQUE (organization_id, idempotency_key)
);

CREATE UNIQUE INDEX api_keys_secret_digest_unique ON api_keys (secret_digest);

-- One request can be charged at most once, whatever the caller retries.
CREATE UNIQUE INDEX ledger_entries_one_charge_per_request
    ON ledger_entries (request_id) WHERE kind = 'charge';
CREATE INDEX ledger_entries_org_sequence_idx ON ledger_entries (organization_id, sequence DESC);

CREATE FUNCTION prevent_ledger_mutation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only; write a correcting row instead', TG_TABLE_NAME;
END;
$$;

CREATE TRIGGER ledger_entries_immutable
    BEFORE UPDATE OR DELETE ON ledger_entries
    FOR EACH ROW EXECUTE FUNCTION prevent_ledger_mutation();
CREATE TRIGGER ledger_entries_no_truncate
    BEFORE TRUNCATE ON ledger_entries
    FOR EACH STATEMENT EXECUTE FUNCTION prevent_ledger_mutation();
CREATE TRIGGER model_prices_immutable
    BEFORE UPDATE OR DELETE ON model_prices
    FOR EACH ROW EXECUTE FUNCTION prevent_ledger_mutation();

INSERT INTO schema_migrations (version) VALUES (2) ON CONFLICT (version) DO NOTHING;

COMMIT;
