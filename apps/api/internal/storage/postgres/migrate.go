package postgres

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
)

//go:embed migrations/*.up.sql
var migrationFiles embed.FS

type migration struct {
	version int64
	file    string
}

// migrationLockID serializes concurrent migration runs; the value is arbitrary.
const migrationLockID = 7_214_039_001

func listMigrations() ([]migration, error) {
	files, err := fs.Glob(migrationFiles, "migrations/*.up.sql")
	if err != nil {
		return nil, err
	}
	migrations := make([]migration, 0, len(files))
	for _, file := range files {
		number, _, _ := strings.Cut(path.Base(file), "_")
		version, err := strconv.ParseInt(number, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("migration %s has no numeric version: %w", file, err)
		}
		migrations = append(migrations, migration{version: version, file: file})
	}
	slices.SortFunc(migrations, func(a, b migration) int { return int(a.version - b.version) })
	return migrations, nil
}

// Migrate applies every pending migration in order. Each script owns its
// transaction and records its version. It must use a direct connection:
// session advisory locks do not work through a transaction pool.
func (r *Repository) Migrate(ctx context.Context) error {
	migrations, err := listMigrations()
	if err != nil {
		return err
	}
	connection, err := r.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer connection.Release()
	if _, err := connection.Exec(ctx, `SELECT pg_advisory_lock($1)`, int64(migrationLockID)); err != nil {
		return fmt.Errorf("lock migrations: %w", err)
	}
	defer func() {
		_, _ = connection.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, int64(migrationLockID))
	}()
	if _, err := connection.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version bigint PRIMARY KEY,
			applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
		return fmt.Errorf("ensure schema migrations table: %w", err)
	}
	for _, item := range migrations {
		var applied bool
		if err := connection.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = $1)`, item.version).Scan(&applied); err != nil {
			return fmt.Errorf("read migration version: %w", err)
		}
		if applied {
			continue
		}
		script, err := migrationFiles.ReadFile(item.file)
		if err != nil {
			return fmt.Errorf("read %s: %w", item.file, err)
		}
		if _, err := connection.Exec(ctx, string(script)); err != nil {
			_, _ = connection.Exec(context.WithoutCancel(ctx), `ROLLBACK`)
			return fmt.Errorf("apply %s: %w", item.file, err)
		}
	}
	return nil
}
