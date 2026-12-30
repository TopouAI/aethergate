BEGIN;

-- ModelDock is the only outside system that models may run on. A platform
-- administrator enters its address and key in the Console.
CREATE TABLE modeldock_connection (
    id boolean PRIMARY KEY DEFAULT true CHECK (id), -- at most one row
    base_url text NOT NULL,
    -- Encrypted with AETHERGATE_VAULT_KEK and bound to base_url, so the key
    -- cannot be sent to another address. No route returns it.
    sealed_key jsonb NOT NULL,
    key_saved_at timestamptz NOT NULL,
    enabled boolean NOT NULL,
    checked_at timestamptz NOT NULL,
    check_problem text NOT NULL, -- empty when the last check passed
    check_latency_ms bigint NOT NULL,
    model_count integer NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- ModelDock's own name for the model. NULL means that the model runs on our own
-- engine and its requests never leave our servers.
ALTER TABLE models ADD COLUMN modeldock_model text CHECK (modeldock_model <> '');

INSERT INTO schema_migrations (version) VALUES (4)
ON CONFLICT (version) DO NOTHING;

COMMIT;
