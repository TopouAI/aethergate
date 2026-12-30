-- Forgets the ModelDock address and key. Models that ran on ModelDock are
-- disabled first, because without the column they would count as our own.
BEGIN;
UPDATE models SET status = 'disabled' WHERE modeldock_model IS NOT NULL;
ALTER TABLE models DROP COLUMN IF EXISTS modeldock_model;
DROP TABLE IF EXISTS modeldock_connection;
DELETE FROM schema_migrations WHERE version = 4;
COMMIT;
