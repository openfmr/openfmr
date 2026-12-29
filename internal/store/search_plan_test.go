package store

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/testdb"
)

// TestSearchesUseIndexes makes sure that searches stay fast when there is a lot of data.
// It counts the 8 kB pages PostgreSQL reads, which unlike time does not depend on the machine.
// The tables have thousands of pages, so reading a whole table is far over every limit here.
func TestSearchesUseIndexes(t *testing.T) {
	s, a, _ := open(t)
	ctx := t.Context()
	admin := testdb.Connect(t, strings.Replace(ownerURL(s), "openfmr_owner:test@", "postgres:test@", 1))
	param := func(name string) int { return s.params.ids[name] }
	for _, x := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO search_system (tenant_id, uri) VALUES (1, 'http://a')`, nil},
		{`INSERT INTO resource (tenant_id, res_type, id, version_id, last_updated, content)
			SELECT 1, 'Patient', 'p' || n, 1, '2025-01-01'::timestamptz + n * interval '1 minute', '{"resourceType":"Patient"}' FROM generate_series(1, 5000) n`, nil},
		{`INSERT INTO idx_string (tenant_id, rid, param_id, norm, exact) SELECT 1, rid, $1, md5(id), md5(id) FROM resource`, []any{param("Patient.name")}},
		{`INSERT INTO idx_token (tenant_id, rid, param_id, system, code) SELECT 1, rid, $1, 1, 'mrn' || id FROM resource`, []any{param("Patient.identifier")}},
		// 100 codes; code c1 is on a tenth of all observations. Each patient has 20.
		{`INSERT INTO resource (tenant_id, res_type, id, version_id, last_updated, content, s_patient, s_system, s_code, s_start, s_end, s_low, s_high)
			SELECT 1, 'Observation', 'o' || n, 1, '2025-01-01'::timestamptz + n * interval '1 second', '{"resourceType":"Observation"}', p.rid, 1,
				CASE WHEN n % 10 = 0 THEN 'c1' ELSE 'c' || n % 100 END, d, d, n % 1000, n % 1000
			FROM generate_series(1, 100000) n CROSS JOIN LATERAL (SELECT '2020-01-01'::timestamptz + (n * 7919 % 100000) * interval '20 minutes' AS d) x
			JOIN (SELECT rid, row_number() OVER (ORDER BY rid) AS i FROM resource) p ON p.i = 1 + n * 31 % 5000`, nil},
		{`INSERT INTO resource_extra_code (tenant_id, rid, res_type, system, code, s_patient, s_start, s_end, s_low, s_high)
			SELECT 1, rid, res_type, 0, 'local-' || s_code, s_patient, s_start, s_end, s_low, s_high FROM resource WHERE res_type = 'Observation'`, nil},
		{`INSERT INTO idx_quantity (tenant_id, rid, param_id, code, low, high, exact_low, exact_high)
			SELECT 1, rid, $1, 'mg', s_low, s_high, s_low, s_high FROM resource WHERE res_type = 'Observation'`, []any{param("Observation.value-quantity")}},
		{`INSERT INTO idx_token (tenant_id, rid, param_id, system, code) SELECT 1, rid, $1, 1, 'final' FROM resource WHERE res_type = 'Observation'`,
			[]any{param("Observation.status")}},
		{`INSERT INTO idx_reference (tenant_id, rid, param_id, target_type, target_id)
			SELECT 1, rid, $1, 'Encounter', 'e' || rid % 20000 FROM resource WHERE res_type = 'Observation'`, []any{param("Observation.encounter")}},
		{`INSERT INTO resource (tenant_id, res_type, id, version_id, last_updated, content)
			SELECT 1, 'Encounter', 'e' || n, 1, '2025-01-01', '{"resourceType":"Encounter"}' FROM generate_series(1, 20000) n`, nil},
		{`INSERT INTO resource_compartment (tenant_id, patient_rid, rid) SELECT 1, coalesce(s_patient, rid), rid FROM resource WHERE res_type <> 'Encounter'`, nil},
		{`INSERT INTO access_user (tenant_id, issuer, subject, all_patients) SELECT 1, $1, u, false FROM unnest('{few,many}'::text[]) u`, []any{testIssuer}},
		{`INSERT INTO access_patient (tenant_id, user_id, patient_rid) SELECT 1, user_id, rid FROM access_user JOIN resource
			ON res_type = 'Patient' AND substr(id, 2)::int <= CASE subject WHEN 'few' THEN 50 ELSE 1500 END`, nil},
		// Teams whose patients come from visits, among many visits that have ended. "short" has 50 patients, "long" 1,500.
		{`INSERT INTO access_team (tenant_id, name) VALUES (1, 'short'), (1, 'long')`, nil},
		{`INSERT INTO access_team_source (tenant_id, team_id, kind, target) SELECT 1, team_id, 'visit', 'Location/' || name FROM access_team`, nil},
		{`INSERT INTO access_link (tenant_id, rid, patient_rid, kind, target, ended_at)
			SELECT 1, v.rid, p.rid, 'visit', 'Location/' || name, CASE WHEN v.n <= CASE name WHEN 'short' THEN 50 ELSE 1500 END THEN 'infinity'::timestamptz ELSE '2021-01-01' END
			FROM (SELECT rid, row_number() OVER (ORDER BY rid) AS n FROM resource WHERE res_type = 'Encounter') v
			JOIN (SELECT rid, row_number() OVER (ORDER BY rid) AS n FROM resource WHERE res_type = 'Patient') p ON p.n = 1 + v.n % 5000, access_team`, nil},
		// Each observation has two components: k1 to k100 with a number, and the common k0.
		{`INSERT INTO idx_token (tenant_id, rid, param_id, system, code, part) SELECT 1, rid, $1, 1, 'k' || CASE part WHEN 1 THEN 1 + rid % 100 ELSE 0 END, part
			FROM resource, generate_series(1, 2) part WHERE res_type = 'Observation'`, []any{param("Observation.component-code")}},
		{`INSERT INTO idx_quantity (tenant_id, rid, param_id, code, low, high, exact_low, exact_high, part)
			SELECT 1, rid, $1, 'mg', n, n, n, n, part FROM (SELECT rid, part, rid / 100 % 1000 AS n FROM resource, generate_series(1, 2) part WHERE res_type = 'Observation') x`,
			[]any{param("Observation.component-value-quantity")}},
		{`INSERT INTO resource_version (tenant_id, rid, version_id, res_type, last_updated, method, patients)
			SELECT 1, rid, 1, res_type, last_updated, 'DELETE', ARRAY[coalesce(s_patient, rid)] FROM resource`, nil},
		{`VACUUM ANALYZE`, nil},
	} {
		if _, err := admin.Exec(ctx, x.sql, x.args...); err != nil {
			t.Fatalf("%s: %v", x.sql, err)
		}
	}

	one := Caller{Issuer: testIssuer, AllPatients: true, OnePatient: true, Patient: "p7"}
	few, many := Caller{Issuer: testIssuer, Subject: "few"}, Caller{Issuer: testIssuer, Subject: "many"} // 50 and 1,500 patients
	short, long := Caller{Issuer: testIssuer, Teams: []string{"short"}}, Caller{Issuer: testIssuer, Teams: []string{"long"}}
	type test struct {
		query  string
		pages  int
		lookup int // to find linked records first
	}
	check := func(c Caller, tt test) {
		t.Helper()
		typ, query, _ := strings.Cut(tt.query, "?")
		form, err := url.ParseQuery(query)
		if err != nil {
			t.Fatal(err)
		}
		q, err := search.Parse(typ, form, "http://x/aa/fhir", time.UTC, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		err = s.InTenant(ctx, a, c, func(tx *Tx) error {
			b, err := tx.newBuilder(ctx, q)
			if err != nil {
				return err
			}
			sql, _ := b.selectRows(segment{limit: 21})
			lookup := 0
			pages, out, err := explain(ctx, tx, sql, b.args)
			if err != nil {
				return err
			}
			// Looking up the linked records counts too.
			var add func(c *search.Clause) error
			add = func(c *search.Clause) error {
				if c.Link == nil {
					return nil
				}
				for i := range c.Link.To {
					to := &c.Link.To[i]
					if sql, args := b.findSQL(to); sql != "" {
						n, _, err := explain(ctx, tx, sql, args)
						if err != nil {
							return err
						}
						t.Logf("%4d pages  to look up %s", n, to.Type)
						lookup += n
					}
					if err := add(&to.Clause); err != nil {
						return err
					}
				}
				return nil
			}
			for i := range q.Clauses {
				if err := add(&q.Clauses[i]); err != nil {
					return err
				}
			}
			t.Logf("%4d pages  %s %s", pages, tt.query, c.Subject+c.Patient)
			if lookup > tt.lookup {
				t.Errorf("%s: looking up linked records read %d pages", tt.query, lookup)
			}
			if pages > tt.pages {
				t.Errorf("%s read %d pages, want at most %d\n%s\n%s", tt.query, pages, tt.pages, sql, out)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s: %v", tt.query, err)
		}
	}
	// Finding the patients of a team, which comes before every request of its members.
	for _, c := range []Caller{short, long} {
		err := s.InTenant(ctx, a, c, func(tx *Tx) error {
			pages, out, err := explain(ctx, tx, `SELECT patient_rid FROM (`+teamPatients("$2::int[]")+`) x LIMIT 1001`, []any{1, tx.access.teamIDs()})
			t.Logf("%4d pages  patients of the team %s", pages, c.Teams[0])
			if err == nil && pages > 60 {
				t.Errorf("finding the patients of the team %s read %d pages\n%s", c.Teams[0], pages, out)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// Reading that is not a search.
	for _, c := range []Caller{everyone, one, few} {
		err := s.InTenant(ctx, a, c, func(tx *Tx) error {
			patient, _, err := tx.find(ctx, "Patient", "p7")
			if err != nil {
				return err
			}
			var rids []int64
			if err := tx.tx.QueryRow(ctx, `SELECT array_agg(rid) FROM resource WHERE tenant_id = 1 AND s_patient = $1`, patient).Scan(&rids); err != nil {
				return err
			}
			look := func(name string, limit int) func(sql string, args []any) error {
				return func(sql string, args []any) error {
					pages, out, err := explain(ctx, tx, sql, args)
					t.Logf("%4d pages  %s %s", pages, name, c.Subject+c.Patient)
					if err == nil && pages > limit {
						t.Errorf("%s read %d pages, want at most %d\n%s\n%s", name, pages, limit, sql, out)
					}
					return err
				}
			}
			errs := []error{
				look("$everything", 300)(tx.everythingSQL(EverythingQuery{}, []string{"Observation", "Encounter"}, patient, 0, 21)),
				look("records it refers to", 300)(tx.linkedSQL([]string{"Encounter", "Organization"}, rids)),
			}
			if c.AllPatients && !c.OnePatient { // for the others, it has to look for their few versions among all
				last := Record{Version: 1, LastUpdated: time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)}
				errs = append(errs,
					look("history of a type", 200)(tx.typeHistorySQL("Observation", time.Time{}, nil, 0, 21)),
					look("its later page", 200)(tx.typeHistorySQL("Observation", time.Time{}, &last, 50000, 21)))
			}
			return errors.Join(errs...)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []test{
		{"Observation?", 80, 0},
		{"Observation?_sort=date", 80, 0},
		{"Observation?_sort=-_lastUpdated", 80, 3000},
		{"Observation?patient=p7", 80, 0},
		{"Observation?patient=p7,p8", 100, 0},
		{"Observation?code=http://a|c1", 80, 0},
		{"Observation?code=c1", 80, 0},
		{"Observation?code=local-c1", 200, 0},
		{"Observation?code=c1,c2,local-c3", 200, 0},
		{"Observation?patient=p7&code=c1", 80, 0},
		{"Observation?patient=p7&_sort=date", 80, 0},
		{"Observation?patient=p7&date=ge2021", 80, 0},
		{"Observation?code=c1&date=ge2021-03&date=lt2021-04", 150, 0},
		{"Observation?code=c1&date=2020-02-03", 80, 0},
		{"Observation?date=2022-02-03", 80, 0},
		{"Observation?code=c1&value-quantity=gt500", 400, 0},
		{"Observation?code=c1&status=final", 300, 500},
		{"Observation?code=nothing", 80, 0},
		{"Observation?_id=o55", 80, 0},
		{"Patient?", 80, 0},
		{"Patient?name=abc", 80, 0},
		{"Patient?identifier=http://a|mrnp77", 80, 0},
		{"Patient?_id=p5", 80, 0},
		{"Observation?code-value-quantity=c1$gt500", 400, 0},
		{"Observation?code-value-quantity=c1$gt500,c2$gt500", 35000, 0}, // checks the value of every c1 and c2
		{"Observation?component-code-value-quantity=k7$gt500", 10000, 0},
		{"Observation?component-code-value-quantity=nothing$gt500", 100, 0},
		{"Observation?patient=p7&component-code-value-quantity=k7$gt500", 10000, 0},
		{"Observation?combo-code-value-quantity=c2$gt500", 10000, 0},

		// Linked records. The first group are few enough to look up first.
		{"Observation?patient.name=abc", 100, 100},
		{"Observation?patient.identifier=mrnp77", 100, 100},
		{"Observation?patient.identifier=mrnp77&code=c1", 100, 100},
		{"Observation?encounter._id=e5", 150, 100},
		{"Observation?patient.name=a&code=c1", 800, 300},
		{"Patient?_has:Observation:patient:code=nothing", 80, 100},
		{"Patient?_has:Observation:patient:_id=o55", 80, 100},
		{"Encounter?_has:Observation:encounter:_id=o55", 100, 100},
		// In these, too many linked records match.
		{"Observation?patient.name:missing=false", 400, 200},
		{"Observation?encounter._lastUpdated=ge2020", 500, 3000},
		{"Patient?_has:Observation:patient:code=c1", 1500, 600},
		{"Patient?_has:Observation:patient:status=final", 500, 4000}, // three pages for each of 1,001 records,
		{"Encounter?_has:Observation:encounter:status=final&_sort=-_lastUpdated", 1000, 4000},
		{"Encounter?_has:Observation:encounter:patient.name:missing=false&_sort=-_lastUpdated", 1500, 14000},
	} {
		check(everyone, tt)
	}
	// Callers who are limited to some patients. PostgreSQL can start from all records of their patients,
	// about 4 pages each, or read other records in order and check each one.
	for _, tt := range []struct {
		caller Caller
		test
	}{
		{one, test{"Observation?", 300, 0}}, // of 21 records
		{one, test{"Observation?code=c1", 300, 0}},
		{one, test{"Observation?code=local-c1", 300, 0}},
		{one, test{"Observation?_sort=-_lastUpdated", 300, 0}},
		{one, test{"Observation?patient=p7&code=c1", 80, 0}},
		{one, test{"Observation?patient=p4000", 0, 0}},
		{one, test{"Encounter?", 200, 0}},
		{one, test{"Patient?", 20, 0}},
		{one, test{"Observation?patient.name:missing=false", 300, 50}},
		{one, test{"Patient?_has:Observation:patient:code=c1", 50, 300}},
		{few, test{"Observation?", 10000, 0}}, // of 1,050 records
		{few, test{"Observation?code=c1", 10000, 0}},
		{few, test{"Observation?date=2022-02-03", 1000, 0}},
		{few, test{"Observation?patient=p7", 400, 0}},
		{few, test{"Observation?patient=p7&code=c1", 80, 0}},
		{few, test{"Observation?_id=o55", 80, 0}},
		{few, test{"Patient?", 400, 0}},
		{few, test{"Patient?name=abc", 80, 0}},
		{few, test{"Patient?_has:Observation:patient:code=c1", 400, 10000}},
		{short, test{"Observation?", 10000, 0}},
		{short, test{"Observation?code=c1", 10000, 0}},
		{short, test{"Observation?patient=p7&code=c1", 80, 0}},
		{short, test{"Observation?_id=o55", 80, 0}},
		{short, test{"Patient?", 400, 0}},
		{long, test{"Observation?", 3000, 0}},
		{long, test{"Observation?code=c1", 3000, 0}},
		{long, test{"Observation?patient=p7&code=c1", 150, 0}},
		{long, test{"Observation?_id=o55", 150, 0}},
		{long, test{"Patient?", 20000, 0}},
		{many, test{"Observation?", 2000, 0}}, // of 31,500 records
		{many, test{"Observation?code=c1", 2000, 0}},
		{many, test{"Observation?code=local-c1", 2000, 0}},
		{many, test{"Observation?patient=p7&code=c1", 80, 0}},
		{many, test{"Observation?_id=o55", 80, 0}},
		{many, test{"Encounter?", 80, 0}},
		{many, test{"Patient?", 10000, 0}},
		{many, test{"Observation?patient.name:missing=false", 2000, 10000}},
		// Finding the components takes 8,744 pages without a limit on patients. The rest is checking whose each match is.
		{one, test{"Observation?component-code-value-quantity=k7$gt500", 13000, 0}},
		{few, test{"Observation?component-code-value-quantity=k7$gt500", 13000, 0}},
		{many, test{"Observation?component-code-value-quantity=k7$gt500", 13000, 0}},
	} {
		check(tt.caller, tt.test)
	}

	// Each of these starts from a page of 20 results.
	for _, tt := range []struct {
		from, name string
		back       bool
		pages      int
	}{
		{"Observation", "Observation.patient", false, 400},
		{"Observation", "Observation.encounter", false, 400},
		{"Patient", "Observation.patient", true, 800}, // adds 400 observations
		{"Encounter", "Observation.encounter", true, 1000},
	} {
		typ, code, _ := strings.Cut(tt.name, ".")
		err := s.InTenant(ctx, a, everyone, func(tx *Tx) error {
			var rids []int64
			if err := tx.tx.QueryRow(ctx, `SELECT array_agg(rid) FROM (SELECT rid FROM resource WHERE res_type = $1 ORDER BY rid LIMIT 20) x`, tt.from).Scan(&rids); err != nil {
				return err
			}
			sql, args := tx.includeSQL(search.Include{Param: search.Find(typ, code), Back: tt.back}, tt.from, rids)
			pages, out, err := explain(ctx, tx, sql, args)
			t.Logf("%4d pages  include %s, back %v", pages, tt.name, tt.back)
			if pages > tt.pages {
				t.Errorf("%s read %d pages, want at most %d\n%s", tt.name, pages, tt.pages, out)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Right after many records were saved, PostgreSQL knows nothing about them yet and expects to find
// one. It must not choose a plan that is only good for one: that took 27 seconds for 350 records.
func TestSearchWithoutStatistics(t *testing.T) {
	s, a, _ := open(t)
	ctx := t.Context()
	admin := testdb.Connect(t, strings.Replace(ownerURL(s), "openfmr_owner:test@", "postgres:test@", 1))
	param := func(name string) int { return s.params.ids[name] }
	for _, x := range []struct {
		sql  string
		args []any
	}{
		{`ALTER TABLE resource SET (autovacuum_enabled = false)`, nil},
		{`ALTER TABLE resource_extra_code SET (autovacuum_enabled = false)`, nil},
		{`ALTER TABLE idx_token SET (autovacuum_enabled = false)`, nil},
		{`ALTER TABLE idx_quantity SET (autovacuum_enabled = false)`, nil},
		{`INSERT INTO resource (tenant_id, res_type, id, version_id, last_updated, content, s_code, s_start, s_end, s_low, s_high)
			SELECT 1, 'Observation', 'o' || n, 1, now(), '{"resourceType":"Observation"}', 'c' || n % 4, now(), now(), n, n FROM generate_series(1, 400) n`, nil},
		{`INSERT INTO resource_extra_code (tenant_id, rid, res_type, system, code, s_start, s_end, s_low, s_high)
			SELECT 1, rid, res_type, 0, 'x' || s_code, s_start, s_end, s_low, s_high FROM resource`, nil},
		{`INSERT INTO idx_quantity (tenant_id, rid, param_id, code, low, high, exact_low, exact_high)
			SELECT 1, rid, p, 'mg', s_low, s_high, s_low, s_high FROM resource, unnest($1::int[]) p`,
			[]any{[]int{param("Observation.value-quantity"), param("Observation.combo-value-quantity")}}},
		{`INSERT INTO idx_token (tenant_id, rid, param_id, system, code, part) SELECT 1, rid, $1, 0, 'k' || rid % 4, 1 FROM resource`, []any{param("Observation.component-code")}},
		{`INSERT INTO idx_quantity (tenant_id, rid, param_id, code, low, high, exact_low, exact_high, part)
			SELECT 1, rid, $1, 'mg', s_low, s_high, s_low, s_high, 1 FROM resource`, []any{param("Observation.component-value-quantity")}},
	} {
		if _, err := admin.Exec(ctx, x.sql, x.args...); err != nil {
			t.Fatalf("%s: %v", x.sql, err)
		}
	}
	for _, tt := range []struct {
		query string
		pages int
	}{
		{"combo-code-value-quantity=c1$gt5,k2$gt5", 3000}, // was 522,765
		{"component-code-value-quantity=k1$gt5", 3000},    // was 389,593
		// This is not a list of alternatives, so it is written in another way. Counting still compares
		// each match with every number. That is slower than it must be, but only until there are statistics.
		{"code-value-quantity=c1$gt5", 10000},
	} {
		query := tt.query
		form, err := url.ParseQuery(query)
		if err != nil {
			t.Fatal(err)
		}
		q, err := search.Parse("Observation", form, "http://x/aa/fhir", time.UTC, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, what := range []string{"rows", "count"} {
			err = s.InTenant(ctx, a, everyone, func(tx *Tx) error {
				b, err := tx.newBuilder(ctx, q)
				if err != nil {
					return err
				}
				var sql string
				if what == "rows" {
					sql, _ = b.selectRows(segment{limit: 21})
				} else {
					sql = b.count()
				}
				pages, out, err := explain(ctx, tx, sql, b.args)
				t.Logf("%6d pages  %s %s", pages, what, query)
				if pages > tt.pages {
					t.Errorf("%s of %s read %d pages\n%s", what, query, pages, out)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

// explain runs a query and returns the number of pages it read, and its plan.
func explain(ctx context.Context, tx *Tx, sql string, args []any) (pages int, out []byte, err error) {
	if err := tx.tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+sql, args...).Scan(&out); err != nil {
		return 0, nil, err
	}
	var plan []struct {
		Plan struct {
			Hit  int `json:"Shared Hit Blocks"`
			Read int `json:"Shared Read Blocks"`
		}
	}
	if err := json.Unmarshal(out, &plan); err != nil {
		return 0, nil, err
	}
	return plan[0].Plan.Hit + plan[0].Plan.Read, out, nil
}

// Without the server's address, records that use full addresses would be missing from searches.
func TestIndexingNeedsAddress(t *testing.T) {
	s, a, _ := open(t)
	ctx := t.Context()
	owner := testdb.Connect(t, ownerURL(s))
	building := `UPDATE search_param SET status = 'building' WHERE code = 'name'`
	if _, err := owner.Exec(ctx, building); err != nil {
		t.Fatal(err)
	}
	if err := PrepareSearch(ctx, owner, "", func(string) {}); err != nil {
		t.Errorf("an empty database needs no address: %v", err)
	}
	err := s.InTenant(ctx, a, everyone, func(tx *Tx) error {
		_, err := tx.tx.Exec(ctx, oneRow[0])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, building); err != nil {
		t.Fatal(err)
	}
	if err := PrepareSearch(ctx, owner, "", func(string) {}); err == nil {
		t.Error("records were indexed without the server's address")
	}
	if err := PrepareSearch(ctx, owner, "https://fhir.example.org", func(string) {}); err != nil {
		t.Error(err)
	}
}
