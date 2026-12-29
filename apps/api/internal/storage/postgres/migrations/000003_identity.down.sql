BEGIN;

DROP TABLE auth_events, login_attempts, user_password_links, user_sessions, users;
COMMENT ON TABLE members IS NULL;
COMMENT ON TABLE roles IS NULL;
COMMENT ON TABLE role_bindings IS NULL;
DELETE FROM schema_migrations WHERE version = 3;

COMMIT;
