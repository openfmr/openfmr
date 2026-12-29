package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/testdb"
)

const testIssuer = "https://login.example.org"

var everyone = Caller{AllPatients: true}

// open returns a store with two tenants, "a" and "b".
func open(t *testing.T) (s *Store, a, b Tenant) {
	t.Helper()
	urls := testdb.New(t)
	owner := testdb.Connect(t, urls.Owner)
	if err := PrepareSearch(t.Context(), owner, "", func(string) {}); err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"aa", "bb"} {
		if err := database.CreateTenant(t.Context(), owner, slug, "Test "+slug); err != nil {
			t.Fatal(err)
		}
		if err := database.AddIssuer(t.Context(), owner, slug, testIssuer, "api"); err != nil {
			t.Fatal(err)
		}
	}
	s, err := Open(t.Context(), urls.App)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, lookup(t, s, "aa"), lookup(t, s, "bb")
}

// ownerURL connects to the same database as the owner role.
func ownerURL(s *Store) string {
	return strings.Replace(s.pool.Config().ConnString(), database.AppRole, database.OwnerRole, 1)
}

func lookup(t *testing.T, s *Store, slug string) Tenant {
	t.Helper()
	tenant, _, err := s.LookupIssuer(t.Context(), slug, testIssuer)
	if err != nil {
		t.Fatal(err)
	}
	return tenant
}

// oneRow adds one row for tenant 1 to every tenant table.
var oneRow = []string{
	`INSERT INTO resource (tenant_id, res_type, id, version_id, last_updated, content) VALUES (1, 'Patient', 'p', 1, now(), '{}')`,
	`INSERT INTO resource_version (tenant_id, rid, version_id, res_type, last_updated, method, content, dict_id) SELECT 1, rid, 1, 'Patient', now(), 'POST', '', 1 FROM resource`,
	`INSERT INTO resource_extra_code (tenant_id, rid, res_type, code) SELECT 1, rid, 'Patient', 'x' FROM resource`,
	`INSERT INTO resource_compartment (tenant_id, patient_rid, rid) SELECT 1, rid, rid FROM resource`,
	`INSERT INTO idx_token (tenant_id, rid, param_id, code) SELECT 1, rid, 1, 'x' FROM resource`,
	`INSERT INTO idx_string (tenant_id, rid, param_id, norm, exact) SELECT 1, rid, 1, 'x', 'x' FROM resource`,
	`INSERT INTO idx_date (tenant_id, rid, param_id, low, high) SELECT 1, rid, 1, now(), now() FROM resource`,
	`INSERT INTO idx_quantity (tenant_id, rid, param_id, low, high, exact_low, exact_high) SELECT 1, rid, 1, 1, 1, 1, 1 FROM resource`,
	`INSERT INTO idx_reference (tenant_id, rid, param_id, target_url) SELECT 1, rid, 1, 'x' FROM resource`,
	`INSERT INTO idx_uri (tenant_id, rid, param_id, uri) SELECT 1, rid, 1, 'x' FROM resource`,
	`INSERT INTO search_system (tenant_id, uri) VALUES (1, 'x')`,
	`INSERT INTO audit_event (tenant_id, request_id, issuer, subject, action, outcome) VALUES (1, 'r', 'i', 's', 'read', 'success')`,
	`INSERT INTO audit_patient (tenant_id, patient_id, occurred_at, audit_id) VALUES (1, 'p', now(), gen_random_uuid())`,
	`INSERT INTO bulk_export (tenant_id, export_id, issuer, subject, request, as_of) VALUES (1, 'x', 'i', 's', '', now())`,
	`INSERT INTO bulk_export_file (tenant_id, export_id, number, res_type, deleted, rids, versions) VALUES (1, 'x', 1, 'Patient', false, '{}', '{}')`,
	`INSERT INTO access_emergency (tenant_id, patient_rid, issuer, subject, reason, ends_at) SELECT 1, rid, 'i', 's', 'x', now() FROM resource`,
	`INSERT INTO access_link (tenant_id, rid, patient_rid, kind, target) SELECT 1, rid, 1, 'visit', 'Location/x' FROM resource`,
}

// readOnly is the same for the tables that the server may only read.
var readOnly = []string{
	`INSERT INTO access_user (tenant_id, issuer, subject, all_patients) VALUES (1, 'https://login.example.org', 's', false)`,
	`INSERT INTO access_patient (tenant_id, user_id, patient_rid) SELECT 1, (SELECT max(user_id) FROM access_user), rid FROM resource`,
	`WITH p AS (INSERT INTO package (name, version, title, fhir_version, checksum) VALUES ('x', '1', '', '4.0.1', '') RETURNING package_id)
		INSERT INTO tenant_package (tenant_id, package_id, chosen) SELECT 1, package_id, true FROM p`,
	`INSERT INTO webhook (tenant_id, name, url, types, secret) VALUES (1, 'x', '', '{}', '')`,
	`INSERT INTO tenant_search_param (tenant_id, res_type, code, kind, expression, targets, url, status) VALUES (1, 'Patient', 'x', 'token', '', '{}', '', 'unsupported')`,
	`INSERT INTO access_team (tenant_id, name) VALUES (1, 'x')`,
	`INSERT INTO access_team_user (tenant_id, team_id, user_id) SELECT 1, (SELECT max(team_id) FROM access_team), (SELECT max(user_id) FROM access_user)`,
	`INSERT INTO access_team_source (tenant_id, team_id, kind, target) SELECT 1, (SELECT max(team_id) FROM access_team), 'visit', 'Location/x'`,
}

func TestTenantsCannotReachEachOther(t *testing.T) {
	s, a, b := open(t)
	ctx := t.Context()
	if a.id != 1 {
		t.Fatalf("tenant a has id %d; oneRow expects 1", a.id)
	}
	err := s.InTenant(ctx, a, everyone, func(tx *Tx) error {
		for _, sql := range oneRow {
			if _, err := tx.tx.Exec(ctx, sql); err != nil {
				return fmt.Errorf("%s: %w", sql, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	admin := testdb.Connect(t, strings.Replace(ownerURL(s), database.OwnerRole+":test@", "postgres:test@", 1))
	for _, sql := range readOnly {
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
		err := s.InTenant(ctx, a, everyone, func(tx *Tx) error { _, err := tx.tx.Exec(ctx, sql); return err })
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("the server changed who may reach what: %s: %v", sql, err)
		}
	}

	// This one needs a webhook, so it comes after the others.
	const delivery = `INSERT INTO webhook_delivery (tenant_id, webhook_id, res_type, res_id, version_id, method, changed_at) SELECT 1, rid, 'Patient', 'p', 1, 'PUT', now() FROM resource`
	if _, err := admin.Exec(ctx, `INSERT INTO webhook_delivery (tenant_id, webhook_id, res_type, res_id, version_id, method, changed_at) SELECT 1, webhook_id, 'Patient', 'p', 1, 'PUT', now() FROM webhook`); err != nil {
		t.Fatal(err)
	}
	// And this one needs a team.
	const joined = `INSERT INTO access_team_patient (tenant_id, team_id, patient_rid) SELECT 1, rid, rid FROM resource`
	if _, err := admin.Exec(ctx, `INSERT INTO access_team_patient (tenant_id, team_id, patient_rid) SELECT 1, team_id, rid FROM access_team, resource`); err != nil {
		t.Fatal(err)
	}
	oneRow := append(slices.Clone(oneRow), delivery, joined)

	rows, _ := s.pool.Query(ctx, `SELECT c.relname FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'tenant_id'
		WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition AND c.relrowsecurity`)
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) != len(oneRow)+len(readOnly) {
		t.Fatalf("protected tables = %v (%v); add a row to oneRow or readOnly for each", tables, err)
	}

	count := func(q interface {
		QueryRow(sql string) pgx.Row
	}, table string) (n int) {
		t.Helper()
		if err := q.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, table := range tables {
		if n := count(queryFunc(func(sql string) pgx.Row { return s.pool.QueryRow(ctx, sql) }), table); n != 0 {
			t.Errorf("%s: %d rows visible with no tenant set", table, n)
		}
		_ = s.InTenant(ctx, a, everyone, func(tx *Tx) error {
			if n := count(queryFunc(func(sql string) pgx.Row { return tx.tx.QueryRow(ctx, sql) }), table); n != 1 {
				t.Errorf("%s: tenant a sees %d rows, want its own 1", table, n)
			}
			return nil
		})
		_ = s.InTenant(ctx, b, everyone, func(tx *Tx) error {
			if n := count(queryFunc(func(sql string) pgx.Row { return tx.tx.QueryRow(ctx, sql) }), table); n != 0 {
				t.Errorf("%s: tenant b sees %d rows of tenant a", table, n)
			}
			return nil
		})
		// Deleting is either refused outright or finds nothing to delete.
		_ = s.InTenant(ctx, b, everyone, func(tx *Tx) error {
			tag, err := tx.tx.Exec(ctx, `DELETE FROM `+table)
			if err == nil && tag.RowsAffected() != 0 {
				t.Errorf("%s: tenant b deleted %d rows of tenant a", table, tag.RowsAffected())
			}
			return errors.New("roll back")
		})
	}

	// Tenant b cannot add rows for tenant a, whether or not they point at a's resources.
	for _, sql := range oneRow {
		sql = strings.Replace(sql, "SELECT 1, rid", "SELECT 1, r", 1)
		sql = strings.Replace(sql, "SELECT 1, r, rid", "SELECT 1, r, r", 1)
		sql = strings.Replace(sql, "FROM resource", "FROM (VALUES (1)) x(r)", 1)
		err := s.InTenant(ctx, b, everyone, func(tx *Tx) error { _, err := tx.tx.Exec(ctx, sql); return err })
		if err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Errorf("tenant b wrote as tenant a: %s: %v", sql, err)
		}
	}
	err = s.InTenant(ctx, b, everyone, func(tx *Tx) error {
		tag, err := tx.tx.Exec(ctx, `UPDATE resource SET version_id = 9`)
		if tag.RowsAffected() != 0 {
			t.Error("tenant b updated a row of tenant a")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

type queryFunc func(sql string) pgx.Row

func (f queryFunc) QueryRow(sql string) pgx.Row { return f(sql) }

// The server role can add history and audit rows but never change or remove them.
func TestHistoryAndAuditAreInsertOnly(t *testing.T) {
	s, a, _ := open(t)
	for _, sql := range []string{
		`UPDATE resource_version SET method = 'PUT'`, `DELETE FROM resource_version`, `TRUNCATE resource_version CASCADE`,
		`UPDATE audit_event SET action = 'x'`, `DELETE FROM audit_event`, `DELETE FROM audit_patient`,
		`UPDATE audit_patient SET patient_id = 'x'`, `SELECT FROM audit_event_default`, `DELETE FROM resource`,
	} {
		err := s.InTenant(t.Context(), a, everyone, func(tx *Tx) error { _, err := tx.tx.Exec(t.Context(), sql); return err })
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s: %v", sql, err)
		}
	}
}

// With a single shared connection, each tenant setting must end with its transaction.
func TestConnectionCarriesNothingOver(t *testing.T) {
	s, a, b := open(t)
	one, err := Open(t.Context(), s.pool.Config().ConnString()+"?pool_max_conns=1")
	if err != nil {
		t.Fatal(err)
	}
	defer one.Close()
	setting := func(q interface {
		QueryRow(sql string) pgx.Row
	}) (v string) {
		if err := q.QueryRow(`SELECT coalesce(current_setting('app.tenant_id', true), '')`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tenant := range []Tenant{a, b, a} {
		for _, result := range []error{nil, errors.New("roll back")} {
			_ = one.InTenant(t.Context(), tenant, everyone, func(tx *Tx) error {
				got := setting(queryFunc(func(sql string) pgx.Row { return tx.tx.QueryRow(t.Context(), sql) }))
				if got != fmt.Sprint(tenant.id) {
					t.Errorf("tenant setting = %q, want %d", got, tenant.id)
				}
				return result
			})
			if got := setting(queryFunc(func(sql string) pgx.Row { return one.pool.QueryRow(t.Context(), sql) })); got != "" {
				t.Errorf("setting after the transaction = %q, want none", got)
			}
		}
	}
}

func TestInTenantNeedsATenant(t *testing.T) {
	s, _, _ := open(t)
	err := s.InTenant(t.Context(), Tenant{}, everyone, func(*Tx) error { t.Error("fn ran without a tenant"); return nil })
	if err == nil {
		t.Error("no error")
	}
}

func TestOpenRefusesUnsafeRoles(t *testing.T) {
	urls := testdb.New(t)
	admin := strings.Replace(urls.Owner, database.OwnerRole+":test@", "postgres:test@", 1)
	if _, err := Open(t.Context(), admin); err == nil || !strings.Contains(err.Error(), "refusing to start") {
		t.Errorf("superuser: %v", err)
	}
	if _, err := Open(t.Context(), urls.Owner); err == nil || !strings.Contains(err.Error(), "refusing to start") {
		t.Errorf("owner: %v", err)
	}
}

func TestSuspendedTenantIsNotFound(t *testing.T) {
	urls := testdb.New(t)
	owner := testdb.Connect(t, urls.Owner)
	if err := errors.Join(
		PrepareSearch(t.Context(), owner, "", func(string) {}),
		database.CreateTenant(t.Context(), owner, "aa", "A"),
		database.AddIssuer(t.Context(), owner, "aa", testIssuer, "api"),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(t.Context(), `UPDATE tenant SET status = 'suspended'`); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), urls.App)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, _, err := s.LookupIssuer(t.Context(), "aa", testIssuer); !errors.Is(err, ErrNotFound) {
		t.Errorf("error = %v, want ErrNotFound", err)
	}
}
