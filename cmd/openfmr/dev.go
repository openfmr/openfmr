package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/admin"
	"github.com/openfmr/openfmr/internal/config"
	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/devlogin"
	"github.com/openfmr/openfmr/internal/store"
)

const (
	devContainer = "openfmr-dev-postgres"
	devVolume    = "openfmr-dev-data"
	// devPassword protects nothing: the database only listens on this computer and holds test data.
	devPassword = "openfmr-dev"
	devTenant   = "demo"
)

// runDev starts everything a developer needs: PostgreSQL in Docker, a tenant, a login
// server that trusts everyone, and the FHIR server. It only listens on this computer, or
// with -container on the container's network, from where compose.yaml passes it on to this computer.
func runDev(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("dev", flag.ContinueOnError)
	flags.SetOutput(out)
	port := flags.Int("port", 8080, "port to listen on")
	container := flags.Bool("container", false, "listen on every address; only for compose.yaml, which keeps it on this computer")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return errUsage
	}
	host := "127.0.0.1"
	if *container {
		host = ""
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, *port))
	if err != nil {
		return fmt.Errorf("%w (choose another port with -port)", err)
	}
	defer listener.Close()

	adminURL := os.Getenv(config.AdminDatabaseURL)
	if adminURL == "" {
		fmt.Fprintln(out, "Starting PostgreSQL in Docker (the first time takes a minute)...")
		if adminURL, err = startPostgres(ctx); err != nil {
			return err
		}
	}
	ownerURL, err := withLogin(adminURL, database.OwnerRole)
	if err != nil {
		return err
	}
	appURL, err := withLogin(adminURL, database.AppRole)
	if err != nil {
		return err
	}
	if err := database.Setup(ctx, adminURL, ownerURL, appURL); err != nil {
		return err
	}

	publicURL := fmt.Sprintf("http://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	if err := prepareDevTenant(ctx, ownerURL, publicURL); err != nil {
		return err
	}
	issuer, err := devlogin.New(publicURL + "/dev")
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	if err := issuer.Register(mux); err != nil {
		return err
	}
	// A real server runs this as a program of its own; see runAdmin.
	owner, err := ownerPool(ctx, ownerURL)
	if err != nil {
		return err
	}
	defer owner.Close()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	management := admin.New(owner, admin.Login{Issuer: publicURL + "/dev", Audience: devlogin.Audience}, log)
	management.AnyHTTP = true
	management.Register(mux)
	fmt.Fprintf(out, `
OpenFMR is starting for development. Use made-up data only: anyone on this computer can log in.

  FHIR address   %[1]s/%[2]s/fhir
  Get a token    curl -X POST %[1]s/dev/token
  Management     %[1]s/admin/v1/tenants, with a token for -d scope=openfmr.manage

Press Ctrl+C to stop.

`, publicURL, devTenant)
	return serve(ctx, listener, appURL, publicURL, mux)
}

func prepareDevTenant(ctx context.Context, ownerURL, publicURL string) error {
	conn, err := database.ConnectOwner(ctx, ownerURL)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := database.Migrate(ctx, conn); err != nil {
		return err
	}
	if err := store.PrepareSearch(ctx, conn, publicURL, func(string) {}); err != nil {
		return err
	}
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT FROM tenant WHERE slug = $1)`, devTenant).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if err := database.CreateTenant(ctx, conn, devTenant, "Demo"); err != nil {
			return err
		}
	}
	return database.AddIssuer(ctx, conn, devTenant, publicURL+"/dev", devlogin.Audience)
}

// startPostgres starts the development database, or finds it already running,
// and returns the administrator's address for it.
func startPostgres(ctx context.Context) (string, error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return "", fmt.Errorf("install Docker, or set %s to use your own PostgreSQL", config.AdminDatabaseURL)
	}
	if _, err := docker(ctx, "container", "inspect", devContainer); err != nil {
		_, err := docker(ctx, "run", "-d", "--name", devContainer, "-p", "127.0.0.1::5432",
			"-e", "POSTGRES_PASSWORD="+devPassword, "-v", devVolume+":/var/lib/postgresql", "postgres:18-alpine")
		if err != nil {
			return "", err
		}
	} else if _, err := docker(ctx, "start", devContainer); err != nil {
		return "", err
	}
	address, err := docker(ctx, "port", devContainer, "5432/tcp")
	if err != nil {
		return "", err
	}
	address, _, _ = strings.Cut(address, "\n")
	adminURL := "postgres://postgres:" + devPassword + "@" + address + "/postgres"

	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		conn, err := pgx.Connect(ctx, adminURL)
		if err == nil {
			return adminURL, conn.Close(ctx)
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("PostgreSQL did not start; see \"docker logs %s\": %w", devContainer, err)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func docker(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", args...).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return "", fmt.Errorf("docker %s: %s", args[0], strings.TrimSpace(string(exit.Stderr)))
	}
	return strings.TrimSpace(string(out)), err
}

func withLogin(adminURL, role string) (string, error) {
	u, err := url.Parse(adminURL)
	if err != nil {
		return "", fmt.Errorf("%s is not a valid address", config.AdminDatabaseURL)
	}
	u.User = url.UserPassword(role, devPassword)
	u.Path = "/openfmr_dev"
	return u.String(), nil
}
