package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openfmr/openfmr/internal/admin"
	"github.com/openfmr/openfmr/internal/config"
	"github.com/openfmr/openfmr/internal/database"
)

// runAdmin runs the management API. It is not part of "serve", because it needs the password of the
// database's owner, which the server that everybody can reach must never have.
func runAdmin(ctx context.Context, args []string, out io.Writer) error {
	if len(args) > 0 {
		fmt.Fprintf(out, `Runs the API for managing tenants, logins and access. It takes no options, only these settings:
  %s  database address for the role %s
  %s        the login server for administrators
  %s      the audience that its tokens must name
  %s        where to listen; %s if not set
`, config.OwnerDatabaseURL, database.OwnerRole, config.AdminIssuer, config.AdminAudience, config.AdminListen, config.DefaultAdminListen)
		if args[0] == "-h" || args[0] == "--help" {
			return nil
		}
		return errUsage
	}
	ownerURL, err := config.Require(config.OwnerDatabaseURL)
	if err != nil {
		return err
	}
	var login admin.Login
	if login.Issuer, err = config.Require(config.AdminIssuer); err != nil {
		return err
	}
	if err := database.CheckIssuer(login.Issuer); err != nil {
		return fmt.Errorf("%s: %w", config.AdminIssuer, err)
	}
	if login.Audience, err = config.Require(config.AdminAudience); err != nil {
		return err
	}
	pool, err := ownerPool(ctx, ownerURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	s := admin.New(pool, login, log)
	mux := http.NewServeMux()
	s.Register(mux)
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Ready(r.Context()); err != nil {
			log.Error("database is not reachable", "error", err)
			http.Error(w, "database is not reachable", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	address := os.Getenv(config.AdminListen)
	if address == "" {
		address = config.DefaultAdminListen
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	defer listener.Close()
	return listen(ctx, listener, mux, log)
}

// ownerPool connects as the owner, and refuses a database that this program was not made for.
func ownerPool(ctx context.Context, ownerURL string) (*pgxpool.Pool, error) {
	if err := database.CheckOwner(ownerURL); err != nil {
		return nil, err
	}
	c, err := pgxpool.ParseConfig(ownerURL)
	if err != nil {
		return nil, err
	}
	c.MaxConns = 4 // few people manage a server at the same time
	c.ConnConfig.RuntimeParams["statement_timeout"] = "30s"
	c.ConnConfig.RuntimeParams["lock_timeout"] = "10s"
	pool, err := pgxpool.NewWithConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	want, err := database.LatestVersion()
	if err == nil {
		var got int
		err = pool.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM schema_migration`).Scan(&got)
		if err == nil && got != want {
			err = fmt.Errorf("the database is at version %d but this program needs %d; run \"openfmr migrate\"", got, want)
		}
	}
	if err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}
