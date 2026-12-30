package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/codelist"
	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/packages"
)

// AddedPackage says what became of one file given to [AddPackages].
type AddedPackage struct {
	packages.ID
	Already     bool     // it was added before
	Definitions int      // how many were saved
	Skipped     []string // files that can't be used, and why
	Missing     []packages.ID
}

// MissingError means that packages which others depend on are neither given nor added before.
type MissingError struct{ Packages []string }

func (e *MissingError) Error() string {
	return "these packages are needed too:\n  " + strings.Join(e.Packages, "\n  ")
}

// AddPackages saves packages, or none of them if anything is wrong. Like the other functions here,
// it needs a connection as the owner role. Unless allowMissing is set, everything the packages
// depend on must be there. No tenant uses them until [UsePackage].
func AddPackages(ctx context.Context, conn *pgx.Conn, files []*packages.File, allowMissing bool) (added []AddedPackage, err error) {
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := lockPackages(ctx, tx); err != nil {
			return err
		}
		known, err := knownPackages(ctx, tx)
		if err != nil {
			return err
		}
		var fresh []*packages.File
		for _, f := range files {
			if sum, ok := known[f.ID]; !ok {
				known[f.ID] = f.Sum[:]
				fresh = append(fresh, f)
			} else if string(sum) != string(f.Sum[:]) {
				return fmt.Errorf("%s was added before from a different file; a published version must not change", f.ID)
			} else {
				a, err := addSearch(ctx, tx, f)
				if err != nil {
					return err
				}
				added = append(added, a)
			}
		}

		versions := map[string][]string{}
		for id := range known {
			versions[id.Name] = append(versions[id.Name], id.Version)
		}
		missing := map[packages.ID][]packages.ID{}
		var names []string
		for _, f := range fresh {
			for _, d := range f.Dependencies {
				if packages.Resolve(d.Version, versions[d.Name]) == "" {
					missing[f.ID] = append(missing[f.ID], d)
					names = append(names, fmt.Sprintf("%s (for %s)", d, f.ID))
				}
			}
		}
		if len(missing) > 0 && !allowMissing {
			return &MissingError{names}
		}

		for _, f := range fresh {
			a, err := addPackage(ctx, tx, f)
			if err != nil {
				return err
			}
			a.Missing = missing[f.ID]
			added = append(added, a)
		}
		if err := linkDependencies(ctx, tx, versions); err != nil {
			return err
		}
		return refreshAllTenants(ctx, tx)
	})
	if err != nil {
		return nil, err
	}
	return added, nil
}

// CodeList is a large code system, from the files of its publisher.
type CodeList struct {
	packages.ID
	URL, SystemVersion string // as records name them
	Codes              []codelist.Entry
}

// AddCodes saves a code system as a package of its own. It returns false if it was added before.
func AddCodes(ctx context.Context, conn *pgx.Conn, c CodeList) (added bool, err error) {
	h := sha256.New()
	write := json.NewEncoder(h)
	if err := write.Encode([]string{"codes", c.URL, c.SystemVersion}); err != nil {
		return false, err
	}
	for _, e := range c.Codes {
		if err := write.Encode(e); err != nil {
			return false, err
		}
	}
	content, err := json.Marshal(map[string]any{
		"resourceType": "CodeSystem", "url": c.URL, "version": c.SystemVersion, "status": "active", "content": "complete", "count": len(c.Codes),
	})
	if err != nil {
		return false, err
	}
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := lockPackages(ctx, tx); err != nil {
			return err
		}
		known, err := knownPackages(ctx, tx)
		if err != nil {
			return err
		}
		if sum, ok := known[c.ID]; ok {
			if string(sum) != string(h.Sum(nil)) {
				return fmt.Errorf("%s was added before with other codes; give this one another version", c.ID)
			}
			return nil
		}
		added = true
		var id int
		if err := tx.QueryRow(ctx, `INSERT INTO package (name, version, title, fhir_version, checksum, has_search) VALUES ($1, $2, $3, '4.0.1', $4, true) RETURNING package_id`,
			c.Name, c.Version, c.URL, h.Sum(nil)).Scan(&id); err != nil {
			return err
		}
		var definition int64
		if err := tx.QueryRow(ctx, `INSERT INTO package_definition (package_id, kind, url, version, describes, content, has_codes)
			VALUES ($1, 'CodeSystem', $2, $3, '', $4, true) RETURNING definition_id`, id, c.URL, c.SystemVersion, content).Scan(&definition); err != nil {
			return err
		}
		_, err = tx.CopyFrom(ctx, pgx.Identifier{"package_code"}, []string{"package_id", "definition_id", "code", "display", "parents"},
			pgx.CopyFromSlice(len(c.Codes), func(i int) ([]any, error) {
				e := c.Codes[i]
				return []any{id, definition, e.Code, e.Display, append([]string{}, e.Parents...)}, nil
			}))
		if err != nil {
			return fmt.Errorf("save %s: %w", c.ID, err)
		}
		// Without this, PostgreSQL may read the whole table for each question.
		if _, err := tx.Exec(ctx, `ANALYZE package_code`); err != nil {
			return err
		}
		versions := map[string][]string{c.Name: {c.Version}}
		for id := range known {
			versions[id.Name] = append(versions[id.Name], id.Version)
		}
		if err := linkDependencies(ctx, tx, versions); err != nil {
			return err
		}
		return refreshAllTenants(ctx, tx)
	})
	return added && err == nil, err
}

// lockPackages makes commands that change packages wait for each other. Reading goes on.
func lockPackages(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `LOCK TABLE package IN SHARE ROW EXCLUSIVE MODE`)
	return err
}

func knownPackages(ctx context.Context, tx pgx.Tx) (map[packages.ID][]byte, error) {
	known := map[packages.ID][]byte{}
	rows, err := tx.Query(ctx, `SELECT name, version, checksum FROM package`)
	if err != nil {
		return nil, err
	}
	var id packages.ID
	var sum []byte
	_, err = pgx.ForEachRow(rows, []any{&id.Name, &id.Version, &sum}, func() error {
		known[id] = slices.Clone(sum)
		return nil
	})
	return known, err
}

func addPackage(ctx context.Context, tx pgx.Tx, f *packages.File) (a AddedPackage, err error) {
	a.ID = f.ID
	var id int
	err = tx.QueryRow(ctx, `INSERT INTO package (name, version, title, fhir_version, checksum, has_search) VALUES ($1, $2, $3, $4, $5, true) RETURNING package_id`,
		f.Name, f.Version, f.Title, f.FHIRVersion, f.Sum[:]).Scan(&id)
	if err != nil {
		return a, err
	}
	for _, d := range f.Dependencies {
		if _, err := tx.Exec(ctx, `INSERT INTO package_dependency (package_id, name, version) VALUES ($1, $2, $3)`, id, d.Name, d.Version); err != nil {
			return a, err
		}
	}
	return a, saveDefinitions(ctx, tx, id, f, &a, func(string) bool { return true })
}

// addSearch saves the search parameters of a package that was added by a version without them.
func addSearch(ctx context.Context, tx pgx.Tx, f *packages.File) (a AddedPackage, err error) {
	a.ID, a.Already = f.ID, true
	var id int
	err = tx.QueryRow(ctx, `UPDATE package SET has_search = true WHERE name = $1 AND version = $2 AND NOT has_search RETURNING package_id`, f.Name, f.Version).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, nil
	} else if err != nil {
		return a, err
	}
	err = saveDefinitions(ctx, tx, id, f, &a, func(kind string) bool { return kind == "SearchParameter" })
	a.Skipped = nil // they were told the first time
	return a, err
}

func saveDefinitions(ctx context.Context, tx pgx.Tx, id int, f *packages.File, a *AddedPackage, wanted func(kind string) bool) error {
	next, stop := iter.Pull2(f.Definitions())
	defer stop()
	n, err := tx.CopyFrom(ctx, pgx.Identifier{"package_definition"},
		[]string{"package_id", "kind", "url", "version", "describes", "content"},
		pgx.CopyFromFunc(func() ([]any, error) {
			for {
				d, err, ok := next()
				if !ok || err != nil {
					return nil, err
				}
				if d.Skipped != "" {
					a.Skipped = append(a.Skipped, d.Name+" "+d.Skipped)
					continue
				}
				if !wanted(d.Kind) {
					continue
				}
				return []any{id, d.Kind, d.URL, d.Version, d.Type, d.Content}, nil
			}
		}))
	if err != nil {
		return fmt.Errorf("save %s: %w", f.ID, err)
	}
	a.Definitions = int(n)
	return nil
}

// linkDependencies connects each dependency that is not linked yet to a package that meets it.
// Links made before stay as they are, so adding a package never changes what others mean.
func linkDependencies(ctx context.Context, tx pgx.Tx, versions map[string][]string) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT name, version FROM package_dependency WHERE found_id IS NULL`)
	if err != nil {
		return err
	}
	open, err := pgx.CollectRows(rows, pgx.RowToStructByPos[packages.ID])
	if err != nil {
		return err
	}
	for _, d := range open {
		found := packages.Resolve(d.Version, versions[d.Name])
		if found == "" {
			continue
		}
		_, err := tx.Exec(ctx, `UPDATE package_dependency d SET found_id = p.package_id FROM package p
			WHERE d.found_id IS NULL AND d.name = $1 AND d.version = $2 AND p.name = $1 AND p.version = $3`, d.Name, d.Version, found)
		if err != nil {
			return err
		}
	}
	return nil
}

// refreshAllTenants gives tenants the packages that theirs were still missing.
func refreshAllTenants(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT tenant_id FROM tenant`)
	if err != nil {
		return err
	}
	tenants, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return err
	}
	for _, tenant := range tenants {
		if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1::int::text, true)`, tenant); err != nil {
			return err
		}
		if err := refreshTenant(ctx, tx, tenant); err != nil {
			return err
		}
	}
	return nil
}

// refreshTenant works out again what the chosen packages of a tenant depend on.
func refreshTenant(ctx context.Context, tx pgx.Tx, tenant int) error {
	if _, err := tx.Exec(ctx, `DELETE FROM tenant_package WHERE tenant_id = $1 AND NOT chosen`, tenant); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		WITH RECURSIVE needed AS (
			SELECT package_id FROM tenant_package WHERE tenant_id = $1
			UNION
			SELECT d.found_id FROM needed JOIN package_dependency d USING (package_id) WHERE d.found_id IS NOT NULL
		)
		INSERT INTO tenant_package (tenant_id, package_id, chosen) SELECT $1, package_id, false FROM needed
		ON CONFLICT DO NOTHING`, tenant)
	if err != nil {
		return err
	}
	return refreshSearch(ctx, tx, tenant)
}

// UsePackage makes a tenant use a package and everything it depends on.
func UsePackage(ctx context.Context, conn *pgx.Conn, slug string, id packages.ID) error {
	return changePackages(ctx, conn, slug, "package-use", id, func(tx pgx.Tx, tenant int) error {
		tag, err := tx.Exec(ctx, `INSERT INTO tenant_package (tenant_id, package_id, chosen)
			SELECT $1, package_id, true FROM package WHERE name = $2 AND version = $3
			ON CONFLICT (tenant_id, package_id) DO UPDATE SET chosen = true`, tenant, id.Name, id.Version)
		if err == nil && tag.RowsAffected() == 0 {
			return &database.Refusal{Message: fmt.Sprintf("there is no package %s; add it with \"openfmr package add\"", id), Missing: true}
		}
		return err
	})
}

// StopPackage undoes [UsePackage]. The package stays for others, and for this tenant too if
// another package it uses depends on it.
func StopPackage(ctx context.Context, conn *pgx.Conn, slug string, id packages.ID) error {
	return changePackages(ctx, conn, slug, "package-stop", id, func(tx pgx.Tx, tenant int) error {
		tag, err := tx.Exec(ctx, `UPDATE tenant_package t SET chosen = false FROM package p
			WHERE t.tenant_id = $1 AND t.chosen AND p.package_id = t.package_id AND p.name = $2 AND p.version = $3`, tenant, id.Name, id.Version)
		if err == nil && tag.RowsAffected() == 0 {
			return &database.Refusal{Message: fmt.Sprintf("this tenant did not choose the package %s", id), Missing: true}
		}
		return err
	})
}

// RefuseProfileErrors sets whether the tenant refuses records that break a profile they name.
func RefuseProfileErrors(ctx context.Context, conn *pgx.Conn, slug string, refuse bool) error {
	return asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		if _, err := tx.Exec(ctx, `UPDATE tenant SET refuse_profile_errors = $2 WHERE tenant_id = $1`, tenant, refuse); err != nil {
			return err
		}
		return commandAudit(ctx, tx, tenant, "package-check", fmt.Sprint("refuse=", refuse))
	})
}

func changePackages(ctx context.Context, conn *pgx.Conn, slug, action string, id packages.ID, fn func(tx pgx.Tx, tenant int) error) error {
	return asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		err := lockPackages(ctx, tx)
		if err == nil {
			err = fn(tx, tenant)
		}
		if err == nil {
			err = refreshTenant(ctx, tx, tenant)
		}
		if err != nil {
			return err
		}
		return commandAudit(ctx, tx, tenant, action, "package="+id.String())
	})
}

// PackageInfo describes a package that was added.
type PackageInfo struct {
	Name, Version string
	Chosen        bool     // by the tenant, rather than needed by another package
	Definitions   int      // how many profiles, value sets and so on it has
	Missing       []string // what it depends on that was never added
}

const packageInfo = `, (SELECT count(*) FROM package_definition d WHERE d.package_id = p.package_id),
	ARRAY(SELECT d.name || '@' || d.version FROM package_dependency d WHERE d.package_id = p.package_id AND d.found_id IS NULL ORDER BY 1)
	FROM package p `

// ListPackages returns the packages a tenant uses, or with an empty slug, all that were added.
func ListPackages(ctx context.Context, conn *pgx.Conn, slug string) (list []PackageInfo, err error) {
	if slug == "" {
		rows, err := conn.Query(ctx, `SELECT p.name, p.version, false`+packageInfo+`ORDER BY p.name, p.package_id`)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[PackageInfo])
	}
	err = asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		rows, err := tx.Query(ctx, `SELECT p.name, p.version, t.chosen`+packageInfo+
			`JOIN tenant_package t USING (package_id) WHERE t.tenant_id = $1 ORDER BY t.chosen DESC, p.name, p.package_id`, tenant)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[PackageInfo])
		return err
	})
	return list, err
}
