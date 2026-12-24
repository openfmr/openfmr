package database

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// MinServerVersion is PostgreSQL 16, in the form PostgreSQL reports it.
const MinServerVersion = 160000

// migrationLock stops two migrations from running at once. The number is arbitrary.
const migrationLock = 7236154021

type migration struct {
	version  int
	name     string
	sql      string
	checksum string
}

func loadMigrations() ([]migration, error) {
	files, err := fs.Glob(migrationFiles, "migrations/*.sql") // sorted by name
	if err != nil {
		return nil, err
	}
	var all []migration
	for i, file := range files {
		name := strings.TrimSuffix(strings.TrimPrefix(file, "migrations/"), ".sql")
		number, _, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(number)
		if err != nil || version != i+1 {
			return nil, fmt.Errorf("migration %s: files must be numbered 0001, 0002 and so on", name)
		}
		sql, err := migrationFiles.ReadFile(file)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(sql)
		all = append(all, migration{version, name, string(sql), hex.EncodeToString(sum[:])})
	}
	return all, nil
}

// LatestVersion is the schema version this program needs.
func LatestVersion() (int, error) {
	all, err := loadMigrations()
	return len(all), err
}

// Migrate brings the schema up to date and returns the names of the migrations it ran.
// Each migration runs in its own transaction, so a failure leaves no half-made change.
func Migrate(ctx context.Context, conn *pgx.Conn) ([]string, error) {
	all, err := loadMigrations()
	if err != nil {
		return nil, err
	}
	var serverVersion int
	if err := conn.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&serverVersion); err != nil {
		return nil, err
	}
	if serverVersion < MinServerVersion {
		return nil, fmt.Errorf("PostgreSQL 16 or newer is required, but this is version %d", serverVersion/10000)
	}

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, int64(migrationLock)); err != nil {
		return nil, err
	}
	defer conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, int64(migrationLock))

	_, err = conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migration (
			version    int PRIMARY KEY,
			name       text NOT NULL,
			checksum   text NOT NULL,
			applied_at timestamptz NOT NULL DEFAULT now()
		);
		GRANT SELECT ON schema_migration TO openfmr_app`)
	if err != nil {
		return nil, fmt.Errorf("create schema_migration: %w", err)
	}

	applied := map[int]string{}
	rows, err := conn.Query(ctx, `SELECT version, checksum FROM schema_migration`)
	if err != nil {
		return nil, err
	}
	var version int
	var checksum string
	_, err = pgx.ForEachRow(rows, []any{&version, &checksum}, func() error {
		applied[version] = checksum
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(applied) > len(all) {
		return nil, fmt.Errorf("the database is at version %d, newer than this program knows (%d)", len(applied), len(all))
	}

	var ran []string
	for _, m := range all {
		if sum, ok := applied[m.version]; ok {
			if sum != m.checksum {
				return ran, fmt.Errorf("migration %s was changed after it ran", m.name)
			}
			continue
		}
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, m.sql); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migration (version, name, checksum) VALUES ($1, $2, $3)`,
				m.version, m.name, m.checksum)
			return err
		})
		if err != nil {
			return ran, fmt.Errorf("migration %s: %w", m.name, err)
		}
		ran = append(ran, m.name)
	}
	return ran, createAuditPartitions(ctx, conn, time.Now(), 12)
}

// createAuditPartitions makes the monthly audit tables for this month and the months after it.
// Rows with no month table go to the default partition, so running this late loses nothing,
// but a month that already has rows there can't get its own table until they are moved.
func createAuditPartitions(ctx context.Context, conn *pgx.Conn, from time.Time, months int) error {
	first := time.Date(from.UTC().Year(), from.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	for _, parent := range []string{"audit_event", "audit_patient"} {
		for i := range months + 1 {
			start := first.AddDate(0, i, 0)
			name := parent + start.Format("_2006_01")
			var exists bool
			if err := conn.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists); err != nil {
				return err
			}
			if exists {
				continue
			}
			sql := fmt.Sprintf(`CREATE TABLE %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')`,
				name, parent, start.Format(time.RFC3339), start.AddDate(0, 1, 0).Format(time.RFC3339))
			if _, err := conn.Exec(ctx, sql); err != nil {
				return fmt.Errorf("create audit partition %s: %w", name, err)
			}
		}
	}
	return nil
}
