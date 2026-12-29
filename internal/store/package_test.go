package store

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/packages"
	"github.com/openfmr/openfmr/internal/testdb"
)

// testPackage makes a package with one profile. Dependencies are given as "name@version".
func testPackage(t *testing.T, id, content string, dependencies ...string) *packages.File {
	t.Helper()
	name, version, _ := strings.Cut(id, "@")
	var needs []string
	for _, d := range dependencies {
		n, v, _ := strings.Cut(d, "@")
		needs = append(needs, fmt.Sprintf("%q:%q", n, v))
	}
	path := filepath.Join(t.TempDir(), "p.tgz")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	z := gzip.NewWriter(out)
	w := tar.NewWriter(z)
	for _, f := range [][2]string{
		{"package.json", fmt.Sprintf(`{"name":%q,"version":%q,"fhirVersions":["4.0.1"],"dependencies":{%s}}`, name, version, strings.Join(needs, ","))},
		{"p.json", content},
	} {
		if err := errors.Join(
			w.WriteHeader(&tar.Header{Name: "package/" + f[0], Mode: 0o600, Size: int64(len(f[1])), Typeflag: tar.TypeReg}),
			func() error { _, err := w.Write([]byte(f[1])); return err }(),
		); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), z.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
	f, err := packages.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func profile(url string) string {
	return `{"resourceType":"StructureDefinition","url":"` + url + `","version":"1","type":"Patient"}`
}

func TestPackages(t *testing.T) {
	s, a, b := open(t)
	ctx := t.Context()
	owner := testdb.Connect(t, ownerURL(s))
	add := func(allowMissing bool, files ...*packages.File) error {
		_, err := AddPackages(ctx, owner, files, allowMissing)
		return err
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	list := func(slug string) string {
		t.Helper()
		infos, err := ListPackages(ctx, owner, slug)
		must(err)
		var all []string
		for _, p := range infos {
			line := fmt.Sprint(p.Name, "@", p.Version, " ", p.Definitions)
			if p.Chosen {
				line += " chosen"
			}
			if len(p.Missing) > 0 {
				line += fmt.Sprint(" missing ", p.Missing)
			}
			all = append(all, line)
		}
		return strings.Join(all, "; ")
	}
	// visible is what the running server sees when it works for a tenant.
	visible := func(tenant Tenant) string {
		t.Helper()
		var urls []string
		must(s.InTenant(ctx, tenant, everyone, func(tx *Tx) error {
			rows, err := tx.tx.Query(ctx, `SELECT d.url FROM package_definition d JOIN package p USING (package_id) ORDER BY 1`)
			if err != nil {
				return err
			}
			urls, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}))
		return strings.Join(urls, " ")
	}
	expect := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s = %q, want %q", what, got, want)
		}
	}
	id := func(s string) packages.ID {
		id, err := packages.ParseID(s)
		must(err)
		return id
	}

	national := testPackage(t, "national@1.0.0", profile("n"), "base@1.0.x", "lists@2.0.0")
	base := testPackage(t, "base@1.0.3", profile("b"), "deep@1.0.0")
	deep := testPackage(t, "deep@1.0.0", profile("d"), "base@1.0.3") // a circle must not matter
	lists := testPackage(t, "lists@2.0.0", profile("l"))

	// Everything or nothing.
	var missing *MissingError
	if err := add(false, national, base, deep); !errors.As(err, &missing) || len(missing.Packages) != 1 || missing.Packages[0] != "lists@2.0.0 (for national@1.0.0)" {
		t.Errorf("missing = %v", err)
	}
	if err := add(false, deep, base, testPackage(t, "bad@1.0.0", `{"resourceType":"ValueSet","url":"`+strings.Repeat("x", 100_000)+`\u0000"}`)); err == nil {
		t.Error("a definition that can't be saved was accepted")
	}
	expect("after failures", list(""), "")

	must(add(true, national, base, deep)) // in any order
	must(add(false, national))            // again, which changes nothing
	expect("all", list(""), "base@1.0.3 1; deep@1.0.0 1; national@1.0.0 1 missing [lists@2.0.0]")
	if err := add(true, testPackage(t, "base@1.0.3", profile("other"))); err == nil || !strings.Contains(err.Error(), "different file") {
		t.Errorf("changed package: %v", err)
	}

	expect("before use", visible(a), "")
	must(UsePackage(ctx, owner, "aa", id("national@1.0.0")))
	expect("tenant a", visible(a), "b d n")
	expect("tenant b", visible(b), "")
	expect("list of a", list("aa"), "national@1.0.0 1 chosen missing [lists@2.0.0]; base@1.0.3 1; deep@1.0.0 1")

	// What was missing reaches the tenant by itself. A newer correction changes nothing.
	must(add(false, lists, testPackage(t, "base@1.0.4", profile("b4"))))
	expect("tenant a, completed", visible(a), "b d l n")
	expect("list of a, completed", list("aa"), "national@1.0.0 1 chosen; base@1.0.3 1; deep@1.0.0 1; lists@2.0.0 1")

	must(UsePackage(ctx, owner, "aa", id("deep@1.0.0")))
	must(StopPackage(ctx, owner, "aa", id("national@1.0.0")))
	expect("tenant a, after stop", visible(a), "b d")
	if err := StopPackage(ctx, owner, "aa", id("base@1.0.3")); err == nil {
		t.Error("stopped a package that was not chosen")
	}
	if err := UsePackage(ctx, owner, "aa", id("nothing@1.0.0")); err == nil {
		t.Error("used a package that does not exist")
	}
	if err := UsePackage(ctx, owner, "zz", id("deep@1.0.0")); err == nil {
		t.Error("a tenant that does not exist used a package")
	}

	must(s.InTenant(ctx, a, everyone, func(tx *Tx) error {
		var n int
		err := tx.tx.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE action IN ('package-use', 'package-stop') AND query LIKE 'package=%@1.0.0'`).Scan(&n)
		if n != 3 {
			t.Errorf("audit records = %d, want 3", n)
		}
		return err
	}))
	for _, sql := range []string{
		`INSERT INTO tenant_package SELECT 2, package_id, true FROM package`, `DELETE FROM package_definition`,
		`UPDATE package SET title = 'x'`, `DELETE FROM package_dependency`,
	} {
		err := s.InTenant(ctx, b, everyone, func(tx *Tx) error { _, err := tx.tx.Exec(ctx, sql); return err })
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("the server changed packages: %s: %v", sql, err)
		}
	}
}
