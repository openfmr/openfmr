package database_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/testdb"
)

func TestMigrateTwiceChangesNothing(t *testing.T) {
	urls := testdb.New(t)
	if err := database.Setup(t.Context(), urls.Admin, urls.Owner, urls.App); err != nil {
		t.Fatal("second setup:", err)
	}
	ran, err := database.Migrate(t.Context(), testdb.Connect(t, urls.Owner))
	if err != nil || len(ran) != 0 {
		t.Fatalf("second migrate ran %v, error %v", ran, err)
	}
}

func TestMigrateRefusesChangedMigration(t *testing.T) {
	conn := testdb.Connect(t, testdb.New(t).Owner)
	if _, err := conn.Exec(t.Context(), `UPDATE schema_migration SET checksum = 'x' WHERE version = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Migrate(t.Context(), conn); err == nil || !strings.Contains(err.Error(), "changed after it ran") {
		t.Fatalf("error = %v", err)
	}
}

func TestSetupRefusesWrongRole(t *testing.T) {
	urls := testdb.Empty(t)
	if err := database.Setup(t.Context(), urls.Admin, urls.Admin, urls.App); err == nil {
		t.Fatal("setup accepted the administrator as owner")
	}
}

// Every table that holds tenant data must have forced row-level security. The exceptions
// are read before the tenant is known, or are partitions the server has no rights on.
func TestEveryTenantTableIsProtected(t *testing.T) {
	conn := testdb.Connect(t, testdb.New(t).Owner)
	unprotected := column(t, conn, `
		SELECT c.relname FROM pg_class c
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'tenant_id'
		WHERE c.relkind IN ('r', 'p') AND c.relnamespace = 'public'::regnamespace
		AND NOT c.relispartition AND NOT (c.relrowsecurity AND c.relforcerowsecurity)
		ORDER BY 1`)
	if want := []string{"tenant", "tenant_issuer"}; !slices.Equal(unprotected, want) {
		t.Errorf("tables without forced row-level security = %v, want %v", unprotected, want)
	}
	exposed := column(t, conn, `
		SELECT relname FROM pg_class WHERE relispartition AND relkind = 'r'
		AND has_table_privilege('openfmr_app', oid, 'SELECT, INSERT, UPDATE, DELETE')`)
	if len(exposed) > 0 {
		t.Errorf("the server role can reach these partitions directly: %v", exposed)
	}
	partitions := column(t, conn, `SELECT relname FROM pg_class WHERE relispartition AND relkind = 'r'`)
	if len(partitions) != 2*(13+1) {
		t.Errorf("audit partitions = %d, want 28", len(partitions))
	}
}

func column(t *testing.T, conn *pgx.Conn, sql string) []string {
	t.Helper()
	rows, err := conn.Query(t.Context(), sql)
	if err != nil {
		t.Fatal(err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return values
}
