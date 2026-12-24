package database_test

import (
	"fmt"
	"os"
	"path/filepath"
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

// Records that existed before the access rules keep working for limited callers, as far as is known
// whose they are.
func TestAccessMigrationKeepsWhatIsKnown(t *testing.T) {
	urls := testdb.Empty(t)
	if err := database.Setup(t.Context(), urls.Admin, urls.Owner, urls.App); err != nil {
		t.Fatal(err)
	}
	owner := testdb.Connect(t, urls.Owner)
	run := func(sql string) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	migrate := func(pattern string) {
		t.Helper()
		files, err := filepath.Glob("migrations/" + pattern)
		if err != nil || len(files) == 0 {
			t.Fatalf("migrations = %v, %v", files, err)
		}
		for _, file := range files {
			sql, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			run(string(sql))
		}
	}
	migrate("000[1-3]_*.sql")
	run(`INSERT INTO tenant (slug, name) VALUES ('aa', 'A'), ('bb', 'B')`)
	run(`INSERT INTO tenant_issuer (tenant_id, issuer, audience) VALUES (1, 'https://a', 'x')`)
	for tenant := range 2 {
		run(fmt.Sprintf(`SELECT set_config('app.tenant_id', '%d', false)`, tenant+1))
		run(fmt.Sprintf(`
			INSERT INTO resource (tenant_id, res_type, id, version_id, last_updated, content) VALUES (%[1]d, 'Patient', 'p', 2, now(), '{}');
			INSERT INTO resource_version (tenant_id, rid, version_id, res_type, last_updated, method, content, dict_id)
				SELECT %[1]d, rid, v, 'Patient', now(), 'PUT', '', 1 FROM resource, generate_series(1, 2) v;
			INSERT INTO resource_compartment (tenant_id, patient_rid, rid) SELECT %[1]d, rid, rid FROM resource`, tenant+1))
	}
	run(`SELECT set_config('app.tenant_id', '', false)`)
	migrate("0004_*.sql")
	for tenant := range 2 {
		run(fmt.Sprintf(`SELECT set_config('app.tenant_id', '%d', false)`, tenant+1))
		got := column(t, owner, `SELECT version_id || ' ' || coalesce((patients = ARRAY[rid])::text, 'unknown') FROM resource_version ORDER BY version_id`)
		if want := []string{"1 unknown", "2 true"}; !slices.Equal(got, want) {
			t.Errorf("tenant %d: versions = %v, want %v", tenant+1, got, want)
		}
	}
	if got := column(t, owner, `SELECT all_patients || ' ' || patient_claim FROM tenant_issuer`); !slices.Equal(got, []string{"true patient"}) {
		t.Errorf("an existing login server = %v, want its old access", got)
	}
}

func TestIssuerAccess(t *testing.T) {
	owner := testdb.Connect(t, testdb.New(t).Owner)
	const issuer = "https://a.example"
	setting := func(want string) {
		t.Helper()
		if got := column(t, owner, `SELECT all_patients || ' ' || patient_claim || ' ' || audience FROM tenant_issuer`); !slices.Equal(got, []string{want}) {
			t.Errorf("setting = %v, want %s", got, want)
		}
	}
	works := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	works(database.CreateTenant(t.Context(), owner, "aa", "A"))
	works(database.AddIssuer(t.Context(), owner, "aa", issuer, "x"))
	setting("false patient x") // a new login server gives access to nobody
	works(database.SetIssuerAccess(t.Context(), owner, "aa", issuer, "all", ""))
	works(database.SetIssuerAccess(t.Context(), owner, "aa", issuer, "", "pat"))
	works(database.AddIssuer(t.Context(), owner, "aa", issuer, "y"))
	setting("true pat y")
	works(database.SetIssuerAccess(t.Context(), owner, "aa", issuer, "listed", ""))
	setting("false pat y")
	if database.SetIssuerAccess(t.Context(), owner, "aa", issuer, "some", "") == nil || database.SetIssuerAccess(t.Context(), owner, "aa", "https://b", "all", "") == nil {
		t.Error("a wrong setting was accepted")
	}
}
