// Package testdb gives each test its own empty database on a real PostgreSQL server.
package testdb

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/database"
)

// URLs connect to one test database as each role.
type URLs struct {
	Admin, Owner, App string
}

// New creates a database and migrates it. The database is dropped when the test ends.
// Without OPENFMR_TEST_ADMIN_URL the test is skipped; scripts/test.sh sets it.
func New(t testing.TB) URLs {
	t.Helper()
	urls := Empty(t)
	if err := database.Setup(t.Context(), urls.Admin, urls.Owner, urls.App); err != nil {
		t.Fatal(err)
	}
	conn := Connect(t, urls.Owner)
	if _, err := database.Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	return urls
}

// Empty returns URLs for a database that does not exist yet.
func Empty(t testing.TB) URLs {
	t.Helper()
	admin := os.Getenv("OPENFMR_TEST_ADMIN_URL")
	if admin == "" {
		t.Skip("needs PostgreSQL: run scripts/test.sh")
	}
	name := "test_" + strings.ToLower(rand.Text())
	t.Cleanup(func() {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	return URLs{
		Admin: admin,
		Owner: withUser(t, admin, database.OwnerRole, name),
		App:   withUser(t, admin, database.AppRole, name),
	}
}

func withUser(t testing.TB, admin, user, db string) string {
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(user, "test")
	u.Path = "/" + db
	return u.String()
}

// Connect opens a connection that closes when the test ends.
func Connect(t testing.TB, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}
