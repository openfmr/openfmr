package store

import (
	"bytes"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/packages"
	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/testdb"
)

func language(expression string) string {
	return `{"resourceType":"SearchParameter","url":"http://x/language","code":"speaks","status":"active","base":["Patient"],"type":"token","expression":"` + expression + `"}`
}

// ownList describes the parameters of a tenant, with their numbers.
func ownList(t *testing.T, conn *pgx.Conn) (s string) {
	t.Helper()
	err := conn.QueryRow(t.Context(), `SELECT coalesce(string_agg(param_id || ' ' || expression || ' ' || status, '; ' ORDER BY param_id), '') FROM tenant_search_param`).Scan(&s)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOwnSearchFollowsPackages(t *testing.T) {
	ctx := t.Context()
	s, a, _ := open(t)
	owner := testdb.Connect(t, ownerURL(s))
	admin := testdb.Connect(t, strings.Replace(ownerURL(s), "openfmr_owner:test@", "postgres:test@", 1))
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	id := func(version string) packages.ID { return packages.ID{Name: "country", Version: version} }
	v1 := testPackage(t, "country@1.0.0", language("Patient.communication.language"))
	_, err := AddPackages(ctx, owner, []*packages.File{v1,
		testPackage(t, "country@1.1.0", language("Patient.communication.language")),
		testPackage(t, "country@2.0.0", language("Patient.language")),
	}, false)
	must(err)
	base := tenantBase(testURL, "aa")
	save := func(name, language string) {
		t.Helper()
		o, err := fhir.Parse([]byte(`{"resourceType":"Patient","language":"x` + language + `","communication":[{"language":{"coding":[{"code":"` + language + `"}]}}]}`))
		must(err)
		values, _ := search.Extract("Patient", o, base, time.UTC)
		must(s.InTenant(ctx, a, everyone, func(tx *Tx) error {
			_, _, err := tx.Update(ctx, "Patient", name, Document{Object: o, Values: values, Base: base, Zone: time.UTC}, nil)
			return err
		}))
	}
	finds := func(s *Store, a Tenant, code string) (n int) {
		t.Helper()
		must(s.InTenant(ctx, a, everyone, func(tx *Tx) error {
			q, err := tx.SearchSet().Parse("Patient", url.Values{"speaks": {code}}, base, time.UTC, time.Now())
			if err != nil {
				return err
			}
			found, err := tx.Search(ctx, q)
			if err == nil {
				n = len(found.Matches)
			}
			return err
		}))
		return n
	}
	for i := range 5 {
		save(fmt.Sprint("p", i), "ne")
	}
	defer func(was int) { ownBatch = was }(ownBatch)
	ownBatch = 2

	must(UsePackage(ctx, owner, "aa", id("1.0.0")))
	must(s.PrepareOwnSearch(ctx, testURL))
	first := ownList(t, admin)
	if !strings.HasSuffix(first, "Patient.communication.language ready") || finds(s, a, "ne") != 5 {
		t.Fatalf("first: %s, %d found", first, finds(s, a, "ne"))
	}

	// The same definition in a newer package needs no work. Another one does, and replaces it.
	must(UsePackage(ctx, owner, "aa", id("1.1.0")))
	must(StopPackage(ctx, owner, "aa", id("1.0.0")))
	if got := ownList(t, admin); got != first {
		t.Errorf("after a newer package: %s, before: %s", got, first)
	}
	must(UsePackage(ctx, owner, "aa", id("2.0.0")))
	if got := ownList(t, admin); !strings.Contains(got, "communication.language removed; ") || !strings.HasSuffix(got, "Patient.language new") {
		t.Errorf("after a change: %s", got)
	}

	// Nothing moves while a request that knows only the old one may still save.
	hold, release, ended := make(chan struct{}), make(chan struct{}), make(chan error)
	go func() {
		ended <- s.InTenant(ctx, a, everyone, func(*Tx) error { close(hold); <-release; return nil })
	}()
	<-hold
	prepared := make(chan error, 1)
	go func() { prepared <- s.PrepareOwnSearch(ctx, testURL) }()
	time.Sleep(300 * time.Millisecond)
	if got := ownList(t, admin); !strings.HasSuffix(got, "Patient.language new") {
		t.Errorf("it did not wait: %s", got)
	}
	close(release)
	must(<-ended)
	must(<-prepared)
	if got := ownList(t, admin); strings.Contains(got, "communication") || !strings.HasSuffix(got, "ready") || finds(s, a, "xne") != 5 {
		t.Errorf("after preparing: %s", got)
	}

	// A search that was understood before a change must not find nothing. It would create duplicates.
	var q *search.Query
	must(s.InTenant(ctx, a, everyone, func(tx *Tx) (err error) {
		q, err = tx.SearchSet().Parse("Patient", url.Values{"speaks": {"xne"}}, base, time.UTC, time.Now())
		return err
	}))
	must(StopPackage(ctx, owner, "aa", id("2.0.0")))
	if err := s.InTenant(ctx, a, everyone, func(tx *Tx) error { _, err := tx.Search(ctx, q); return err }); err == nil || !strings.Contains(err.Error(), "just changed") {
		t.Errorf("an old search: %v", err)
	}
	must(UsePackage(ctx, owner, "aa", id("2.0.0")))
	must(s.PrepareOwnSearch(ctx, testURL))

	// Indexing everything again, as after an update of OpenFMR, keeps the values.
	_, err = admin.Exec(ctx, `UPDATE search_param SET status = 'building' WHERE res_type = 'Patient'`)
	must(err)
	must(PrepareSearch(ctx, owner, testURL, func(string) {}))
	if n := finds(s, a, "xne"); n != 5 {
		t.Errorf("%d found after indexing again", n)
	}

	// A package that an older version added has no search parameters until its file is added again.
	for _, sql := range []string{`DELETE FROM package_definition`, `UPDATE package SET has_search = false`} {
		_, err = admin.Exec(ctx, sql)
		must(err)
	}
	must(StopPackage(ctx, owner, "aa", id("1.1.0")))
	must(StopPackage(ctx, owner, "aa", id("2.0.0")))
	must(UsePackage(ctx, owner, "aa", id("1.0.0")))
	if got := ownList(t, admin); strings.Contains(got, "new") {
		t.Errorf("without definitions: %s", got)
	}
	for _, want := range []int{1, 0} {
		added, err := AddPackages(ctx, owner, []*packages.File{v1}, false)
		must(err)
		if len(added) != 1 || !added[0].Already || added[0].Definitions != want {
			t.Errorf("added again: %+v, want %d", added, want)
		}
	}
	must(s.PrepareOwnSearch(ctx, testURL))
	if n := finds(s, a, "ne"); n != 5 {
		t.Errorf("%d found after the file was added again", n)
	}

	// A restored tenant can use it at once.
	var file bytes.Buffer
	_, err = ExportTenant(ctx, owner, "aa", testURL, &file)
	must(err)
	_, err = RestoreTenant(ctx, owner, bytes.NewReader(file.Bytes()), "copy", testURL)
	must(err)
	if _, err := admin.Exec(ctx, `UPDATE tenant_issuer SET audience = 'api'`); err != nil {
		t.Fatal(err)
	}
	base = tenantBase(testURL, "copy")
	if n := finds(s, lookup(t, s, "copy"), "ne"); n != 5 {
		t.Errorf("%d found in the restored tenant", n)
	}
}
