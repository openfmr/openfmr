package store

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/fhir"
)

// maxDefinitions is how much JSON the definitions in memory may have been made from.
const maxDefinitions = 64 << 20

// definitionCache keeps definitions from packages in memory. It is never out of date, because a
// package never changes, and what a tenant uses is part of the key.
type definitionCache struct {
	mu     sync.Mutex
	size   int
	chosen map[string]int64 // the definition for a set of packages, a kind and an address; 0 means none
	byID   map[int64]any    // shared by all tenants
}

// add makes room by starting again. That is simple, and rare with the packages of a few countries.
func (c *definitionCache) add(size int, save func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.chosen == nil || c.size+size > maxDefinitions {
		c.size, c.chosen, c.byID = 0, map[string]int64{}, map[int64]any{}
	}
	c.size += size
	save()
}

// library finds definitions in the packages of one tenant. It implements [fhir.Library].
type library struct {
	ctx      context.Context
	tx       *Tx
	packages string // identifies the packages in use
}

// Library returns the profiles and code lists that the tenant uses. Row-level security hides all others.
func (t *Tx) Library(ctx context.Context) (fhir.Library, error) {
	l := &library{ctx: ctx, tx: t}
	err := t.tx.QueryRow(ctx, `SELECT coalesce(string_agg(package_id || CASE WHEN chosen THEN '+' ELSE '' END, ',' ORDER BY package_id), '')
		FROM tenant_package WHERE tenant_id = $1`, t.tenant).Scan(&l.packages)
	return l, err
}

func (l *library) Profile(url string) (*fhir.Profile, error) {
	return lookUp(l, "StructureDefinition", url, func(d stored) (*fhir.Profile, error) { return fhir.ReadProfile(d.content), nil })
}

func (l *library) ValueSet(url string) (*fhir.ValueSet, error) {
	return lookUp(l, "ValueSet", url, func(d stored) (*fhir.ValueSet, error) { return fhir.ReadValueSet(d.content) })
}

func (l *library) CodeSystem(url string) (*fhir.CodeSystem, error) {
	found, err := lookUp(l, "CodeSystem", url, readCodeSystem)
	if err != nil || found == nil {
		return nil, err
	}
	if found.hasCodes {
		return found.With(codes{l, found.id}), nil
	}
	return found.CodeSystem, nil
}

type codeSystem struct {
	*fhir.CodeSystem
	id       int64
	hasCodes bool // in package_code
}

func readCodeSystem(d stored) (*codeSystem, error) {
	s, err := fhir.ReadCodeSystem(d.content)
	return &codeSystem{s, d.id, d.hasCodes}, err
}

// codes looks up the codes of a large code system. It implements [fhir.Codes].
type codes struct {
	l  *library
	id int64
}

func (c codes) Have(list []string) (map[string]bool, error) {
	rows, err := c.l.tx.tx.Query(c.l.ctx, `SELECT code FROM package_code WHERE definition_id = $1 AND code = ANY ($2)`, c.id, list)
	if err != nil {
		return nil, err
	}
	found := make(map[string]bool, len(list))
	var code string
	_, err = pgx.ForEachRow(rows, []any{&code}, func() error { found[code] = true; return nil })
	return found, err
}

func (c codes) Under(code, parent string) (found bool, err error) {
	err = c.l.tx.tx.QueryRow(c.l.ctx, `
		WITH RECURSIVE wider (code) AS (
			SELECT u.code FROM package_code c, unnest(c.parents) u (code) WHERE c.definition_id = $1 AND c.code = $2
			UNION
			SELECT u.code FROM wider w JOIN package_code c ON c.definition_id = $1 AND c.code = w.code, unnest(c.parents) u (code)
		)
		SELECT EXISTS (SELECT 1 FROM wider WHERE code = $3)`, c.id, code, parent).Scan(&found)
	return found, err
}

// stored is a definition as it is in the database.
type stored struct {
	id       int64
	content  []byte
	hasCodes bool
}

// lookUp returns nil when no package in use has it, or when what it has can't be read.
func lookUp[T any](l *library, kind, url string, read func(stored) (*T, error)) (*T, error) {
	if l.packages == "" {
		return nil, nil
	}
	cache := l.tx.definitions
	key := l.packages + " " + kind + " " + url
	cache.mu.Lock()
	id, known := cache.chosen[key]
	found, loaded := cache.byID[id].(*T)
	cache.mu.Unlock()
	if known && (id == 0 || loaded) {
		return found, nil
	}

	id, err := l.choose(kind, url)
	if err != nil {
		return nil, err
	}
	if id == 0 {
		cache.add(len(key)+100, func() { cache.chosen[key] = 0 })
		return nil, nil
	}
	cache.mu.Lock()
	found, loaded = cache.byID[id].(*T)
	cache.mu.Unlock()
	size := len(key) + 100
	if !loaded {
		d := stored{id: id}
		if err := l.tx.tx.QueryRow(l.ctx, `SELECT content::text, has_codes FROM package_definition WHERE definition_id = $1`, id).Scan(&d.content, &d.hasCodes); err != nil {
			return nil, err
		}
		if found, err = read(d); err != nil {
			found = nil // the package is broken, so what depends on this is reported as not checked
		}
		size += len(d.content)
	}
	cache.add(size, func() { cache.chosen[key], cache.byID[id] = id, found })
	return found, nil
}

// choose returns the definition with an address such as http://example.org/x or http://example.org/x|1.0.
// When several packages have it, the ones that the tenant chose itself come first, and then the newest.
func (l *library) choose(kind, url string) (int64, error) {
	url, version, versioned := strings.Cut(url, "|")
	rows, err := l.tx.tx.Query(l.ctx, `
		SELECT d.definition_id, d.version, p.version, t.chosen FROM package_definition d
		JOIN package p USING (package_id) JOIN tenant_package t USING (package_id)
		WHERE t.tenant_id = $1 AND d.url = $2 AND d.kind = $3`, l.tx.tenant, url, kind)
	if err != nil {
		return 0, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[candidate])
	if err != nil {
		return 0, err
	}
	if versioned {
		list = slices.DeleteFunc(list, func(c candidate) bool { return c.Version != version })
	}
	if len(list) == 0 {
		return 0, nil
	}
	return slices.MaxFunc(list, candidate.compare).ID, nil
}

// candidate is one of several definitions of the same thing.
type candidate struct {
	ID               int64
	Version, Package string
	Chosen           bool // by the tenant itself, rather than needed by another package
}

// compare returns more than 0 if c is the better choice.
func (c candidate) compare(o candidate) int {
	if c.Chosen != o.Chosen {
		if c.Chosen {
			return 1
		}
		return -1
	}
	return cmp.Or(compareVersions(c.Package, o.Package), cmp.Compare(c.ID, o.ID))
}

// compareVersions compares versions such as 1.10.0 and 1.9.0-ballot. A draft is older than its release.
func compareVersions(a, b string) int {
	a, draftA, isDraftA := strings.Cut(a, "-")
	b, draftB, isDraftB := strings.Cut(b, "-")
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(x), len(y)) {
		var m, n int
		if i < len(x) {
			m, _ = strconv.Atoi(x[i])
		}
		if i < len(y) {
			n, _ = strconv.Atoi(y[i])
		}
		if m != n {
			return cmp.Compare(m, n)
		}
	}
	if isDraftA != isDraftB {
		if isDraftA {
			return -1
		}
		return 1
	}
	return strings.Compare(draftA, draftB)
}

// Profile is a profile that records of a type can name.
type Profile struct{ Type, URL string }

// Profiles returns the profiles in the packages of the tenant, by type and address.
// Definitions of new types, which some packages have, are left out.
func (t *Tx) Profiles(ctx context.Context) ([]Profile, error) {
	rows, err := t.tx.Query(ctx, `
		SELECT DISTINCT d.describes, d.url FROM package_definition d JOIN tenant_package t USING (package_id)
		WHERE t.tenant_id = $1 AND d.kind = 'StructureDefinition' AND d.content->>'derivation' IS DISTINCT FROM 'specialization'
		ORDER BY 1, 2`, t.tenant)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Profile])
}

// Follows returns the definitions of a server that the tenant says it follows.
func (t *Tx) Follows(ctx context.Context) (list []string, err error) {
	err = t.tx.QueryRow(ctx, `SELECT follows FROM tenant WHERE tenant_id = $1`, t.tenant).Scan(&list)
	return list, err
}

// HasCodes reports whether the tenant uses a large code system that it loaded itself.
func (t *Tx) HasCodes(ctx context.Context) (has bool, err error) {
	err = t.tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM package_definition d JOIN tenant_package t USING (package_id)
		WHERE t.tenant_id = $1 AND d.has_codes)`, t.tenant).Scan(&has)
	return has, err
}
