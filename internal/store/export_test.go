package store

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/packages"
	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/testdb"
)

const testURL = "https://fhir.example.org"

// fill saves records of every kind that an export must keep.
func fill(t *testing.T, s *Store, tenant Tenant, owner *pgx.Conn) {
	t.Helper()
	ctx := t.Context()
	base := tenantBase(testURL, tenant.Slug)
	err := s.InTenant(ctx, tenant, everyone, func(tx *Tx) error {
		save := func(typ, id, body string) {
			t.Helper()
			o, err := fhir.Parse([]byte(`{"resourceType":"` + typ + `",` + body + `}`))
			if err != nil {
				t.Fatal(err)
			}
			values, issues := search.Extract(typ, o, base, time.UTC)
			if len(issues) > 0 {
				t.Fatal(issues)
			}
			if _, _, err := tx.Update(ctx, typ, id, Document{Object: o, Patients: fhir.LocalPatients(o, base), Values: values}, nil); err != nil {
				t.Fatal(err)
			}
		}
		save("Patient", "p1", `"name":[{"family":"नेपाली <&> \u2028","given":["Å"]}],"birthDate":"1980-01-02","identifier":[{"system":"urn:x","value":"1"}]`)
		save("Patient", "p1", `"name":[{"family":"Second"}],"active":true`)
		save("Patient", "p2", `"gender":"other","birthDate":"1980-01-02"`)
		save("Patient", "gone", `"active":true`)
		save("Organization", "o", `"name":"City"`)
		save("Location", "w", `"name":"Ward"`)
		save("Encounter", "v", `"status":"in-progress","subject":{"reference":"Patient/p2"},"location":[{"location":{"reference":"Location/w"}}]`)
		observation := func(patient, value string) string {
			return `"status":"final","performer":[{"reference":"Organization/o"},{"reference":"https://other.example.org/Practitioner/1"}],"subject":{"reference":"` + patient + `"},"effectiveDateTime":"2024-05-01T10:00:00+05:45","code":{"coding":[
				{"system":"http://loinc.org","code":"8480-6"},{"system":"urn:local","code":"sys"}]},
				"valueQuantity":{"value":` + value + `,"system":"http://unitsofmeasure.org","code":"mm[Hg]"}`
		}
		save("Observation", "b", observation("Patient/p2", "120"))
		save("Observation", "b", observation("Patient/p1", "120.50")) // moved to another patient
		save("Observation", "link", observation(base+"/Patient/p1", "1e2"))
		save("Patient", "back", `"active":true`)
		if _, err := tx.Delete(ctx, "Patient", "back", nil); err != nil {
			return err
		}
		save("Patient", "back", `"active":false`)
		return tx.Audit(ctx, AuditEntry{RequestID: "r", Issuer: testIssuer, Subject: "nurse", Action: "search", Outcome: "success",
			ResourceType: "Observation", Query: "code=8480-6", Patients: []string{"p1", "p2"}})
	})
	if err != nil {
		t.Fatal(err)
	}
	claim := "groups"
	for _, err := range []error{
		AddAccess(ctx, owner, AccessKey{tenant.Slug, testIssuer, "nurse"}, []string{"p1", "gone"}),
		SetAccess(ctx, owner, AccessKey{tenant.Slug, testIssuer, "boss"}, AccessRule{AllPatients: true}),
		database.SetIssuerAccess(ctx, owner, tenant.Slug, testIssuer, "all", "who"),
		KeepAudit(ctx, owner, tenant.Slug, 400),
		SetIssuer(ctx, owner, tenant.Slug, IssuerInfo{Issuer: testIssuer, Audience: "x", TeamClaim: &claim}),
		SetTeam(ctx, owner, tenant.Slug, "ward", TeamRule{Visit: []string{"Location/w"}, Organization: []string{"Organization/o"}, KeepDays: 3, NewPatients: true, EmergencyHours: 4}),
		ChangeTeam(ctx, owner, tenant.Slug, "ward", TeamChange{AddUsers: []TeamUser{{testIssuer, "nurse"}, {testIssuer, "member"}}, AddPatients: []string{"back", "gone"}}),
		SetTeam(ctx, owner, tenant.Slug, "empty", TeamRule{}),
		RefuseProfileErrors(ctx, owner, tenant.Slug, true),
		ChangeTenant(ctx, owner, tenant.Slug, TenantChange{Follows: &[]string{"http://example.org/server|1.0"}, PublicMetadata: new(true)}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	err = s.InTenant(ctx, tenant, Caller{Issuer: testIssuer, Subject: "nurse"}, func(tx *Tx) error {
		_, _, err := tx.StartEmergency(ctx, &Emergency{ID: "p2", Reason: "नेपाली"}, testIssuer, "nurse", "app")
		return errors.Join(err, tx.Audit(ctx, AuditEntry{RequestID: "e", Issuer: testIssuer, Subject: "nurse", Action: "emergency-access", Outcome: "success", Patients: []string{"p2"}}))
	})
	if err != nil {
		t.Fatal(err)
	}
	if list, err := ListEmergencies(ctx, owner, tenant.Slug, false, "", 9); err != nil || len(list) != 1 {
		t.Fatalf("emergencies: %+v, %v", list, err)
	} else if err := ChangeEmergency(ctx, owner, tenant.Slug, list[0].ID, EmergencyChange{Review: &list[0].Reason}); err != nil {
		t.Fatal(err)
	}
	// A deleted patient stays on the list.
	if err := s.InTenant(ctx, tenant, everyone, func(tx *Tx) error { _, err := tx.Delete(ctx, "Patient", "gone", nil); return err }); err != nil {
		t.Fatal(err)
	}
}

func addTestPackages(t *testing.T, owner *pgx.Conn) {
	t.Helper()
	if _, err := AddPackages(t.Context(), owner, []*packages.File{
		testPackage(t, "base@1", profile("http://b")), testPackage(t, "top@1", profile("http://t"), "base@1")}, false); err != nil {
		t.Fatal(err)
	}
}

// contents lists every row of a tenant without the numbers that differ between databases.
func contents(t *testing.T, conn *pgx.Conn, slug string) string {
	t.Helper()
	const record = `(SELECT res_type || '/' || id FROM resource r WHERE r.tenant_id = x.tenant_id AND r.rid = x.rid)`
	const system = `(SELECT uri FROM search_system s WHERE s.tenant_id = x.tenant_id AND s.system_id = x.system)`
	const patients = `ARRAY(SELECT id FROM resource r WHERE r.tenant_id = x.tenant_id AND r.rid = ANY(x.patients) ORDER BY id)`
	var b strings.Builder
	err := asTenant(t.Context(), conn, slug, func(tx pgx.Tx, tenant int) error {
		for name, sql := range map[string]string{
			"tenant":    `SELECT to_jsonb(x) - 'tenant_id' - 'slug' FROM tenant x WHERE tenant_id = $1`,
			"issuer":    `SELECT to_jsonb(x) - 'tenant_id' FROM tenant_issuer x WHERE tenant_id = $1`,
			"package":   `SELECT p.name, x.chosen FROM tenant_package x JOIN package p USING (package_id) WHERE tenant_id = $1`,
			"user":      `SELECT issuer, subject, all_patients FROM access_user x WHERE tenant_id = $1`,
			"list":      `SELECT u.subject, r.id FROM access_patient x JOIN access_user u USING (tenant_id, user_id) JOIN resource r ON r.tenant_id = x.tenant_id AND r.rid = x.patient_rid WHERE x.tenant_id = $1`,
			"team":      `SELECT to_jsonb(x) - '{tenant_id,team_id}'::text[] FROM access_team x WHERE tenant_id = $1`,
			"member":    `SELECT t.name, u.subject FROM access_team_user x JOIN access_team t USING (tenant_id, team_id) JOIN access_user u USING (tenant_id, user_id) WHERE x.tenant_id = $1`,
			"joined":    `SELECT t.name, r.id FROM access_team_patient x JOIN access_team t USING (tenant_id, team_id) JOIN resource r ON r.tenant_id = x.tenant_id AND r.rid = x.patient_rid WHERE x.tenant_id = $1`,
			"source":    `SELECT t.name, x.kind, x.target FROM access_team_source x JOIN access_team t USING (tenant_id, team_id) WHERE x.tenant_id = $1`,
			"link":      `SELECT ` + record + `, p.id, kind, target, ended_at FROM access_link x JOIN resource p ON p.tenant_id = x.tenant_id AND p.rid = x.patient_rid WHERE x.tenant_id = $1`,
			"record":    `SELECT to_jsonb(x) - '{tenant_id,rid,s_patient,s_system}'::text[], x.content::text, (SELECT uri FROM search_system s WHERE s.tenant_id = $1 AND system_id = s_system), (SELECT id FROM resource r WHERE r.tenant_id = $1 AND r.rid = x.s_patient) FROM resource x WHERE tenant_id = $1`,
			"version":   `SELECT ` + record + `, to_jsonb(x) - '{tenant_id,rid,txid,patients}'::text[], x.patients IS NULL, ` + patients + ` FROM resource_version x WHERE tenant_id = $1`,
			"extra":     `SELECT ` + record + `, to_jsonb(x) - '{tenant_id,rid,s_patient,system}'::text[], ` + system + ` FROM resource_extra_code x WHERE tenant_id = $1`,
			"belongs":   `SELECT ` + record + `, r.id FROM resource_compartment x JOIN resource r ON r.tenant_id = x.tenant_id AND r.rid = x.patient_rid WHERE x.tenant_id = $1`,
			"emergency": `SELECT (SELECT id FROM resource r WHERE r.tenant_id = $1 AND r.rid = x.patient_rid), to_jsonb(x) - '{tenant_id,patient_rid}'::text[] FROM access_emergency x WHERE tenant_id = $1`,
			"token":     `SELECT ` + record + `, to_jsonb(x) - '{tenant_id,rid,system}'::text[], ` + system + ` FROM idx_token x WHERE tenant_id = $1`,
			"string":    `SELECT ` + record + `, to_jsonb(x) - '{tenant_id,rid}'::text[] FROM idx_string x WHERE tenant_id = $1`,
			"date":      `SELECT ` + record + `, to_jsonb(x) - '{tenant_id,rid}'::text[] FROM idx_date x WHERE tenant_id = $1`,
			"quantity":  `SELECT ` + record + `, to_jsonb(x) - '{tenant_id,rid,system}'::text[], ` + system + ` FROM idx_quantity x WHERE tenant_id = $1`,
			"reference": `SELECT ` + record + `, to_jsonb(x) - '{tenant_id,rid}'::text[] FROM idx_reference x WHERE tenant_id = $1`,
			"uri":       `SELECT ` + record + `, to_jsonb(x) - '{tenant_id,rid}'::text[] FROM idx_uri x WHERE tenant_id = $1`,
			"event":     `SELECT to_jsonb(x) - 'tenant_id' FROM audit_event x WHERE tenant_id = $1 AND action NOT IN ('tenant-export', 'tenant-restore')`,
			"about":     `SELECT to_jsonb(x) - 'tenant_id' FROM audit_patient x WHERE tenant_id = $1`,
		} {
			var text string
			if err := tx.QueryRow(t.Context(), `SELECT coalesce(string_agg(q::text, E'\n' ORDER BY q::text COLLATE "C"), '') FROM (`+sql+`) q`, tenant).Scan(&text); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if text == "" && name != "uri" {
				return fmt.Errorf("the test has no %s", name)
			}
			for _, l := range strings.Split(text, "\n") {
				fmt.Fprintf(&b, "%s %s\n", name, l)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(b.String(), "\n")
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func TestExportAndRestore(t *testing.T) {
	ctx := t.Context()
	s, a, b := open(t)
	owner := testdb.Connect(t, ownerURL(s))
	addTestPackages(t, owner)
	fill(t, s, a, owner)
	fill(t, s, b, owner)
	if err := UsePackage(ctx, owner, "aa", packages.ID{Name: "top", Version: "1"}); err != nil {
		t.Fatal(err)
	}
	want := contents(t, owner, "aa")

	var file bytes.Buffer
	n, err := ExportTenant(ctx, owner, "aa", testURL, &file)
	if err != nil {
		t.Fatal(err)
	}
	if n.Records != 9 || n.Versions != 14 || n.Users != 3 || n.Teams != 2 || n.Emergencies != 1 {
		t.Errorf("counts = %+v", n)
	}
	if after := contents(t, owner, "aa"); after != want {
		t.Error("the export changed the tenant")
	}
	if text := unzip(t, file.Bytes()); strings.Contains(text, "/bb/") {
		t.Error("the export has something of another tenant")
	}

	// Another server, where nothing has the same numbers.
	urls := testdb.New(t)
	other := testdb.Connect(t, urls.Owner)
	if err := PrepareSearch(ctx, other, "", func(string) {}); err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"one", "two", "three"} {
		if err := database.CreateTenant(ctx, other, slug, slug); err != nil {
			t.Fatal(err)
		}
	}
	restore := func(data []byte, slug, url string) (Restored, error) {
		return RestoreTenant(ctx, other, bytes.NewReader(data), slug, url)
	}
	if _, err := restore(file.Bytes(), "", testURL); err == nil || !strings.Contains(err.Error(), "top@1; add it first") {
		t.Errorf("without its package: %v", err)
	}
	addTestPackages(t, other)
	r, err := restore(file.Bytes(), "", testURL)
	if err != nil {
		t.Fatal(err)
	}
	if r.Slug != "aa" || r.ExportCounts != n || r.OldAddress != "" || r.OldLinks != 0 {
		t.Errorf("restored = %+v", r)
	}
	if got := contents(t, other, "aa"); got != want {
		t.Errorf("the restored tenant differs:\n%s", difference(want, got))
	}
	if _, err := restore(file.Bytes(), "", testURL); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("a second time: %v", err)
	}
	r, err = restore(file.Bytes(), "copy", testURL)
	if err != nil || r.OldLinks != 1 || r.OldAddress != testURL+"/aa/fhir" {
		t.Errorf("under another name: %+v, %v", r, err)
	}

	// The restored tenant works, also for a user with a list.
	app, err := Open(ctx, urls.App)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	restored := lookup(t, app, "aa")
	nurse := Caller{Issuer: testIssuer, Subject: "nurse"}
	err = app.InTenant(ctx, restored, nurse, func(tx *Tx) error {
		if _, err := tx.Read(ctx, "Observation", "b"); err != nil {
			t.Errorf("a patient on the list: %v", err)
		}
		if _, err := tx.Read(ctx, "Patient", "p2"); err != nil {
			t.Errorf("a patient on the ward: %v", err)
		}
		if _, err := tx.Read(ctx, "Observation", "back"); err == nil {
			t.Error("a record that does not exist can be read")
		}
		_, _, err := tx.Update(ctx, "Patient", "p1", Document{Object: fhir.Object{"resourceType": "Patient"}, Values: &search.Values{}}, nil)
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

func TestDamagedExportsAreRefused(t *testing.T) {
	ctx := t.Context()
	s, a, _ := open(t)
	owner := testdb.Connect(t, ownerURL(s))
	fill(t, s, a, owner)
	var file bytes.Buffer
	if _, err := ExportTenant(ctx, owner, "aa", testURL, &file); err != nil {
		t.Fatal(err)
	}
	good := file.Bytes()
	text := unzip(t, good)
	lines := strings.SplitAfter(text, "\n")
	middle := bytes.Clone(good)
	middle[len(middle)/2] ^= 1
	for name, data := range map[string][]byte{
		"empty":          nil,
		"not an export":  []byte("hello"),
		"other content":  zip(t, "{}\n"),
		"cut":            good[:len(good)/2],
		"end missing":    good[:len(good)-4],
		"changed":        middle,
		"no last line":   zip(t, strings.Join(lines[:len(lines)-2], "")),
		"a line removed": zip(t, strings.Join(append(append([]string{}, lines[:9]...), lines[10:]...), "")),
		"text changed":   zip(t, strings.Replace(text, "Second", "Third!", 1)),
		"more after it":  zip(t, text+"{}\n"),
		"newer format":   zip(t, strings.Replace(text, `"Format":1`, `"Format":2`, 1)),
		"unknown field":  zip(t, strings.Replace(text, `"Format":1`, `"Format":1,"New":1`, 1)),
	} {
		if _, err := RestoreTenant(ctx, owner, bytes.NewReader(data), "copy", testURL); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "SQLSTATE") {
			t.Errorf("%s: %v", name, err)
		}
	}
	var n int
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM tenant`).Scan(&n); err != nil || n != 2 {
		t.Errorf("%d tenants (%v), want the first 2", n, err)
	}
}

func TestCleanAudit(t *testing.T) {
	ctx := t.Context()
	auditBatch = 3
	defer func() { auditBatch = 5000 }()
	s, a, b := open(t)
	owner := testdb.Connect(t, ownerURL(s))
	count := func(slug, where string) (events, patients int) {
		t.Helper()
		err := asTenant(ctx, owner, slug, func(tx pgx.Tx, tenant int) error {
			return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM audit_event WHERE `+where+`), (SELECT count(*) FROM audit_patient)`).Scan(&events, &patients)
		})
		if err != nil {
			t.Fatal(err)
		}
		return events, patients
	}
	for _, tenant := range []Tenant{a, b} {
		err := s.InTenant(ctx, tenant, everyone, func(tx *Tx) error {
			_, err := tx.tx.Exec(ctx, `
				WITH e AS (INSERT INTO audit_event (tenant_id, occurred_at, request_id, issuer, subject, action, outcome)
					SELECT $1, now() - n * interval '1 day', 'r', 'i', 's', 'read', 'success' FROM generate_series(1, 20) n RETURNING *)
				INSERT INTO audit_patient SELECT tenant_id, 'p', occurred_at, audit_id FROM e`, tenant.id)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if done, err := CleanAudit(ctx, owner); err != nil || len(done) != 0 {
		t.Errorf("without a period: %v, %v", done, err)
	}
	if err := KeepAudit(ctx, owner, "aa", 10); err != nil {
		t.Fatal(err)
	}
	done, err := CleanAudit(ctx, owner)
	if err != nil || len(done) != 1 || done[0] != (CleanedAudit{"aa", 11}) {
		t.Errorf("done = %v, %v", done, err)
	}
	if e, p := count("aa", `action = 'read'`); e != 9 || p != 9 {
		t.Errorf("aa has %d events and %d patients, want 9", e, p)
	}
	if e, p := count("bb", `action = 'read'`); e != 20 || p != 20 {
		t.Errorf("bb has %d events and %d patients, want 20", e, p)
	}
	if e, _ := count("aa", `action IN ('audit-keep', 'audit-clean')`); e != 5 {
		t.Errorf("%d records about the cleaning, want 1 and 4", e)
	}
	if err := KeepAudit(ctx, owner, "aa", -1); err == nil {
		t.Error("a negative period was accepted")
	}
}

func unzip(t *testing.T, b []byte) string {
	t.Helper()
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func zip(t *testing.T, text string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if _, err := z.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// difference shows the lines that only one side has.
func difference(want, got string) string {
	var b strings.Builder
	has := func(text, l string) bool { return strings.Contains("\n"+text+"\n", "\n"+l+"\n") }
	for _, l := range strings.Split(want, "\n") {
		if !has(got, l) {
			fmt.Fprintln(&b, "missing:", l)
		}
	}
	for _, l := range strings.Split(got, "\n") {
		if !has(want, l) {
			fmt.Fprintln(&b, "extra:  ", l)
		}
	}
	return b.String()
}
