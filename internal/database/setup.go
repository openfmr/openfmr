// Package database creates the roles and tables that OpenFMR needs.
// It is used by the management commands, never while serving requests.
package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The two roles are explained in docs/design/0001-storage-and-tenancy.md.
const (
	OwnerRole = "openfmr_owner" // owns the tables; used by management commands
	AppRole   = "openfmr_app"   // used by the running server; cannot change history
)

// Setup creates the two roles and the database if they are missing.
// The names and passwords come from the owner and app URLs.
// An existing role or database is left as it is.
func Setup(ctx context.Context, adminURL, ownerURL, appURL string) error {
	owner, err := parseURL(ownerURL, OwnerRole)
	if err != nil {
		return err
	}
	app, err := parseURL(appURL, AppRole)
	if err != nil {
		return err
	}
	if owner.Database != app.Database {
		return errors.New("the owner and server URLs must name the same database")
	}

	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return fmt.Errorf("connect as administrator: %w", err)
	}
	defer admin.Close(context.WithoutCancel(ctx))

	for _, c := range []*pgx.ConnConfig{owner, app} {
		if err := createRole(ctx, admin, c.User, c.Password); err != nil {
			return err
		}
	}

	var exists bool
	err = admin.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_database WHERE datname = $1)`, owner.Database).Scan(&exists)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	db := pgx.Identifier{owner.Database}.Sanitize()
	for _, sql := range []string{
		"CREATE DATABASE " + db + " OWNER " + OwnerRole,
		"REVOKE ALL ON DATABASE " + db + " FROM PUBLIC",
		"GRANT CONNECT ON DATABASE " + db + " TO " + AppRole,
	} {
		if _, err := admin.Exec(ctx, sql); err != nil {
			return fmt.Errorf("create database: %w", err)
		}
	}
	return nil
}

func createRole(ctx context.Context, admin *pgx.Conn, name, password string) error {
	var exists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_roles WHERE rolname = $1)`, name).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	if password == "" {
		return fmt.Errorf("the database URL for %s needs a password", name)
	}
	// CREATE ROLE can't take parameters, so PostgreSQL quotes the values for us.
	var sql string
	err := admin.QueryRow(ctx, `SELECT format(
		'CREATE ROLE %I LOGIN PASSWORD %L NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS NOREPLICATION',
		$1::text, $2::text)`, name, password).Scan(&sql)
	if err != nil {
		return err
	}
	_, err = admin.Exec(ctx, sql)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "42710" || pgErr.Code == "23505") {
		return nil // another setup created it at the same moment
	}
	if err != nil {
		return fmt.Errorf("create role %s: %w", name, err)
	}
	return nil
}

func parseURL(url, wantUser string) (*pgx.ConnConfig, error) {
	c, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("database URL for %s: %w", wantUser, err)
	}
	if c.User != wantUser {
		return nil, fmt.Errorf("the database URL must use the role %s, not %q", wantUser, c.User)
	}
	return c, nil
}

// CheckOwner refuses a database URL for any role but the owner.
func CheckOwner(ownerURL string) error {
	_, err := parseURL(ownerURL, OwnerRole)
	return err
}

// ConnectOwner opens a connection for management commands.
func ConnectOwner(ctx context.Context, ownerURL string) (*pgx.Conn, error) {
	c, err := parseURL(ownerURL, OwnerRole)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, c)
	if err != nil {
		return nil, fmt.Errorf("connect as %s: %w", OwnerRole, err)
	}
	return conn, nil
}
