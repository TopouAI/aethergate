BEGIN;

-- Keys whose secret nobody collected stay unusable: only their digest exists.
ALTER TABLE api_keys DROP COLUMN secret_issued;
ALTER TABLE organizations DROP COLUMN created_by_agent;
DROP TABLE agent_requests, agent_tokens;
DELETE FROM schema_migrations WHERE version = 5;

COMMIT;
