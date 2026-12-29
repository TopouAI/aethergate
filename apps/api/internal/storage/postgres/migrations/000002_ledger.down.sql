-- Destroys all balances, prices and usage. Take a backup first.
BEGIN;
DROP INDEX IF EXISTS api_keys_secret_digest_unique;
DROP TABLE IF EXISTS ledger_entries;
DROP TABLE IF EXISTS gateway_requests;
DROP TABLE IF EXISTS model_prices;
DROP TABLE IF EXISTS ledger_accounts;
DROP FUNCTION IF EXISTS prevent_ledger_mutation();
DELETE FROM schema_migrations WHERE version = 2;
COMMIT;
