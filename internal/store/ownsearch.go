package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
)

// Search parameters that a tenant has because of its packages.
// See docs/design/0005-search-parameters-from-packages.md.

// InvalidError means that a record can't be saved, because a search parameter from a package can't
// read a value in it. Leaving the value out would make searches miss the record.
type InvalidError struct{ Issues []fhir.Issue }

func (e *InvalidError) Error() string { return "a value can't be used for search" }

// ownParams are the parameters of one tenant at one moment.
type ownParams struct {
	key string
	set *search.Set
}

// ownCache keeps them between requests. The key is what the database has now, so it is never out of date.
type ownCache struct {
	mu    sync.Mutex
	byKey map[string]*ownParams
}

func (c *ownCache) get(key string) *ownParams {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byKey[key]
}

func (c *ownCache) add(o *ownParams) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byKey == nil || len(c.byKey) > 1000 { // rare enough to start again
		c.byKey = map[string]*ownParams{}
	}
	c.byKey[o.key] = o
}

// usable are the parameters that new records are saved with. Reading them also takes a lock on the
// table until the transaction ends, which waitForOlder looks at.
const usable = `FROM tenant_search_param WHERE tenant_id = $1 AND status IN ('new', 'preparing', 'ready')`

const ownKey = `SELECT coalesce(string_agg(param_id || CASE status WHEN 'ready' THEN '+' ELSE '' END, ',' ORDER BY param_id), '') ` + usable

// loadOwn returns nil when a tenant has no parameters of its own.
func loadOwn(ctx context.Context, q querier, tenant int) (*ownParams, error) {
	rows, err := q.Query(ctx, `SELECT param_id, res_type, code, kind, expression, targets, status = 'ready' `+usable+` ORDER BY param_id`, tenant)
	if err != nil {
		return nil, err
	}
	var list []*search.Param
	var keys []string
	var id int
	var typ, code, kind, expression string
	var targets []string
	var ready bool
	_, err = pgx.ForEachRow(rows, []any{&id, &typ, &code, &kind, &expression, &targets, &ready}, func() error {
		p, err := search.NewParam(id, typ, code, search.Kind(kind), expression, slices.Clone(targets), ready)
		if err != nil {
			return fmt.Errorf("search parameter %s.%s: %w", typ, code, err)
		}
		key := fmt.Sprint(id)
		if ready {
			key += "+"
		}
		keys, list = append(keys, key), append(list, p)
		return nil
	})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &ownParams{strings.Join(keys, ","), search.NewSet(list)}, nil
}

// useOwn makes the transaction use the tenant's own parameters. key is what ownKey returned.
func (t *Tx) useOwn(ctx context.Context, key string) error {
	if key == "" {
		return nil
	}
	if t.own = t.ownCache.get(key); t.own != nil {
		return nil
	}
	var err error
	if t.own, err = loadOwn(ctx, t.tx, t.tenant); err == nil && t.own != nil {
		t.ownCache.add(t.own)
	}
	return err
}

// SearchSet returns the search parameters of the tenant. nil, which works too, has only those of FHIR.
func (t *Tx) SearchSet() *search.Set {
	if t.own == nil {
		return nil
	}
	return t.own.set
}

// SearchSet is like the method of [Tx], for understanding a request before its transaction starts.
// [Tx.Search] notices if they have changed since.
func (s *Store) SearchSet(ctx context.Context, t Tenant) (set *search.Set, err error) {
	if !t.ownSearch {
		return nil, nil
	}
	err = s.InTenant(ctx, t, Caller{AllPatients: true}, func(tx *Tx) error { set = tx.SearchSet(); return nil })
	return set, err
}

// paramID returns the number of a parameter in the index tables.
func (t *Tx) paramID(resourceType, code string) int {
	if id := t.params.id(resourceType, code); id != 0 {
		return id
	}
	if p := t.SearchSet().Find(resourceType, code); p != nil {
		return p.ID
	}
	return 0
}

// sameOwn refuses a search that was understood when the tenant had other parameters. It would find
// nothing, and a request that creates a record if there is none would then make a duplicate.
func (t *Tx) sameOwn(q *search.Query) error {
	for _, p := range q.Own {
		if now := t.SearchSet().Find(p.Type, p.Code); now == nil || now.ID != p.ID || now.NotReady {
			return &search.Error{Param: p.Code, Message: "has just changed; try again"}
		}
	}
	return nil
}

// withOwn adds what the tenant's own parameters find in a record.
func (t *Tx) withOwn(resourceType string, d Document) (*search.Values, error) {
	if len(t.SearchSet().Own(resourceType)) == 0 {
		return d.Values, nil
	}
	own, issues := t.own.set.Extract(resourceType, d.Object, d.Base, d.Zone)
	if len(issues) > 0 {
		return nil, &InvalidError{issues}
	}
	return d.Values.Add(own), nil
}

// ---- When packages change ----

// refreshSearch works out again which parameters the packages of a tenant bring. The connection
// must be the owner role. The server prepares new ones; see [Store.PrepareOwnSearch].
func refreshSearch(ctx context.Context, tx pgx.Tx, tenant int) error {
	rows, err := tx.Query(ctx, `SELECT d.definition_id, d.version, p.version, t.chosen, d.content::text FROM package_definition d
		JOIN package p USING (package_id) JOIN tenant_package t USING (package_id) WHERE t.tenant_id = $1 AND d.kind = 'SearchParameter'`, tenant)
	if err != nil {
		return err
	}
	type found struct {
		candidate
		Content []byte
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (f found, err error) {
		return f, row.Scan(&f.ID, &f.Version, &f.Package, &f.Chosen, &f.Content)
	})
	if err != nil {
		return err
	}
	slices.SortFunc(list, func(a, b found) int { return b.compare(a.candidate) }) // the best one first

	type param struct{ typ, code, kind, expression, targets, problem string }
	type wanted struct {
		param
		url string
	}
	want := map[string]wanted{}
	var names []string
	for _, f := range list {
		d := search.ReadDefinition(f.Content)
		for _, typ := range d.Types {
			name := typ + "." + d.Code
			if _, ok := want[name]; ok {
				continue
			}
			want[name] = wanted{param{typ, d.Code, string(d.Kind), d.Expression, strings.Join(d.Targets, ","), d.Problem}, d.URL}
			names = append(names, name)
		}
	}

	rows, err = tx.Query(ctx, `SELECT param_id, res_type, code, kind, expression, array_to_string(targets, ','), CASE status WHEN 'unsupported' THEN problem ELSE '' END
		FROM tenant_search_param WHERE tenant_id = $1 AND status <> 'removed'`, tenant)
	if err != nil {
		return err
	}
	var gone []int
	var id int
	var old param
	_, err = pgx.ForEachRow(rows, []any{&id, &old.typ, &old.code, &old.kind, &old.expression, &old.targets, &old.problem}, func() error {
		name := old.typ + "." + old.code
		if want[name].param == old {
			delete(want, name) // keep it, and all that was prepared
		} else {
			gone = append(gone, id)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE tenant_search_param SET status = 'removed' WHERE tenant_id = $1 AND param_id = ANY($2)`, tenant, gone); err != nil {
		return err
	}
	for _, name := range names {
		w, ok := want[name]
		if !ok {
			continue
		}
		status := "new"
		if w.problem != "" {
			status = "unsupported"
		}
		targets := strings.FieldsFunc(w.targets, func(r rune) bool { return r == ',' })
		if targets == nil {
			targets = []string{}
		}
		_, err := tx.Exec(ctx, `INSERT INTO tenant_search_param (tenant_id, res_type, code, kind, expression, targets, url, status, problem)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, tenant, w.typ, w.code, w.kind, w.expression, targets, w.url, status, w.problem)
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE tenant SET own_search = EXISTS (SELECT FROM tenant_search_param WHERE tenant_id = $1) WHERE tenant_id = $1`, tenant)
	return err
}

// OwnSearchParam describes a search parameter that a tenant has because of a package.
type OwnSearchParam struct {
	Type, Code, Kind, URL string
	Status                string // new, preparing, ready, unsupported or failed
	Problem               string
}

// ListOwnSearch returns them all. The connection must be the owner role.
func ListOwnSearch(ctx context.Context, conn *pgx.Conn, slug string) (list []OwnSearchParam, err error) {
	err = asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		rows, err := tx.Query(ctx, `SELECT res_type, code, kind, url, status, problem FROM tenant_search_param
			WHERE tenant_id = $1 AND status <> 'removed' ORDER BY res_type, code`, tenant)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[OwnSearchParam])
		return err
	})
	return list, err
}

// ---- In the background ----

// ownBatch is how many records are indexed in one transaction.
var ownBatch = 100

// KeepSearchReady prepares new search parameters of all tenants until ctx is cancelled. Several
// servers can do it at the same time. publicURL is how clients reach the server.
func (s *Store) KeepSearchReady(ctx context.Context, publicURL string, log *slog.Logger) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		if err := s.PrepareOwnSearch(ctx, publicURL); err != nil && ctx.Err() == nil {
			log.Error("could not prepare search parameters", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// PrepareOwnSearch does what is waiting: it indexes the saved records by new parameters, and deletes
// the values of those that were removed. It can be stopped at any time, and goes on from there.
func (s *Store) PrepareOwnSearch(ctx context.Context, publicURL string) error {
	rows, err := s.pool.Query(ctx, `SELECT tenant_id, slug, timezone FROM tenant WHERE own_search AND status = 'active' ORDER BY tenant_id`)
	if err != nil {
		return err
	}
	tenants, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (t Tenant, err error) {
		var zone string
		if err = row.Scan(&t.id, &t.Slug, &zone); err == nil {
			t.Zone, err = time.LoadLocation(zone)
		}
		return t, err
	})
	if err != nil {
		return err
	}
	var failed error
	for _, t := range tenants {
		if err := s.prepareOwn(ctx, t, tenantBase(publicURL, t.Slug)); err != nil {
			failed = errors.Join(failed, fmt.Errorf("tenant %s: %w", t.Slug, err))
		}
	}
	return failed
}

func (s *Store) prepareOwn(ctx context.Context, t Tenant, base string) error {
	server := Caller{AllPatients: true}
	var fresh, removed []int
	var types []string
	look := func(tx *Tx) error {
		return tx.tx.QueryRow(ctx, `SELECT coalesce(array_agg(param_id) FILTER (WHERE status = 'new'), '{}'), coalesce(array_agg(param_id) FILTER (WHERE status = 'removed'), '{}'),
			coalesce(array_agg(DISTINCT res_type) FILTER (WHERE status IN ('new', 'preparing')), '{}')
			FROM tenant_search_param WHERE tenant_id = $1`, t.id).Scan(&fresh, &removed, &types)
	}
	if err := s.InTenant(ctx, t, server, look); err != nil {
		return err
	}
	if len(fresh)+len(removed) > 0 {
		// A request that began before may still save records without the new ones, or with the removed
		// ones. All that began since know better.
		if err := s.waitForOlder(ctx); err != nil {
			return err
		}
		err := s.InTenant(ctx, t, server, func(tx *Tx) error {
			_, err := tx.tx.Exec(ctx, `UPDATE tenant_search_param SET status = 'preparing' WHERE tenant_id = $1 AND param_id = ANY($2) AND status = 'new'`, t.id, fresh)
			return err
		})
		if err != nil {
			return err
		}
	}
	for _, id := range removed {
		if err := s.forgetOwn(ctx, t, id); err != nil {
			return err
		}
	}
	for _, typ := range types {
		for more := true; more; {
			err := s.InTenant(ctx, t, server, func(tx *Tx) (err error) {
				more, err = tx.indexOwn(ctx, typ, base, t.Zone)
				return err
			})
			var busy *pgconn.PgError
			if errors.As(err, &busy) && busy.Code == "55P03" {
				break // a record is in use, so go on in a moment
			}
			if err != nil {
				return fmt.Errorf("index %s: %w", typ, err)
			}
		}
	}
	return nil
}

// waitForOlder waits until every transaction that has read the parameters by now has ended. It
// doesn't hold up anybody, unlike a lock.
func (s *Store) waitForOlder(ctx context.Context) error {
	const readers = `SELECT coalesce(array_agg(DISTINCT virtualtransaction), '{}') FROM pg_locks
		WHERE relation = 'tenant_search_param'::regclass AND database = (SELECT oid FROM pg_database WHERE datname = current_database()) AND pid <> pg_backend_pid()`
	var older, now []string
	if err := s.pool.QueryRow(ctx, readers).Scan(&older); err != nil {
		return err
	}
	for now = older; slices.ContainsFunc(older, func(v string) bool { return slices.Contains(now, v) }); {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
		if err := s.pool.QueryRow(ctx, readers).Scan(&now); err != nil {
			return err
		}
	}
	return nil
}

// indexOwn indexes the next records of a type by the parameters that are being prepared.
func (t *Tx) indexOwn(ctx context.Context, resourceType, base string, zone *time.Location) (more bool, err error) {
	// If this and a request wait for each other, PostgreSQL stops one of them after a second.
	// Giving up sooner makes sure that it is this one.
	if _, err := t.tx.Exec(ctx, `SET LOCAL lock_timeout = '500ms'`); err != nil {
		return false, err
	}
	// Another server that works on this type has locked these rows, and then this one leaves it alone.
	rows, err := t.tx.Query(ctx, `SELECT param_id, code, kind, expression, targets, position FROM tenant_search_param
		WHERE tenant_id = $1 AND res_type = $2 AND status = 'preparing' ORDER BY position, param_id FOR UPDATE SKIP LOCKED`, t.tenant, resourceType)
	if err != nil {
		return false, err
	}
	var list []*search.Param
	var ids []int
	var after int64
	var id int
	var code, kind, expression string
	var targets []string
	var position int64
	_, err = pgx.ForEachRow(rows, []any{&id, &code, &kind, &expression, &targets, &position}, func() error {
		if len(list) > 0 && position != after {
			return nil // it has its turn when it is the furthest behind
		}
		after = position
		p, err := search.NewParam(id, resourceType, code, search.Kind(kind), expression, slices.Clone(targets), false)
		list, ids = append(list, p), append(ids, id)
		return err
	})
	if err != nil || len(list) == 0 {
		return false, err
	}
	rows, err = t.tx.Query(ctx, `SELECT rid FROM resource WHERE tenant_id = $1 AND res_type = $2 AND rid > $3 AND NOT deleted ORDER BY rid LIMIT $4`,
		t.tenant, resourceType, after, ownBatch)
	if err != nil {
		return false, err
	}
	rids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return false, err
	}
	if len(rids) == 0 {
		_, err := t.tx.Exec(ctx, `UPDATE tenant_search_param SET status = 'ready' WHERE tenant_id = $1 AND param_id = ANY($2)`, t.tenant, ids)
		return true, err // there may be others that are further behind
	}

	// This waits for the first record only, while it holds no other. The rest are taken if they are
	// free. So a request that changes several of them never has to give up because of this.
	content := map[int64][]byte{}
	for _, x := range []struct {
		rids []int64
		how  string
	}{{rids[:1], ""}, {rids[1:], "SKIP LOCKED"}} {
		rows, err := t.tx.Query(ctx, `SELECT rid, content::text FROM resource WHERE tenant_id = $1 AND rid = ANY($2) AND NOT deleted ORDER BY rid FOR UPDATE `+x.how, t.tenant, x.rids)
		if err != nil {
			return false, err
		}
		var rid int64
		var b []byte
		if _, err = pgx.ForEachRow(rows, []any{&rid, &b}, func() error { content[rid] = slices.Clone(b); return nil }); err != nil {
			return false, err
		}
	}
	for i := 1; i < len(rids); i++ {
		if content[rids[i]] == nil { // locked, or deleted a moment ago; the next batch begins here
			rids = rids[:i]
		}
	}

	objects := make([]fhir.Object, len(rids))
	for i, rid := range rids {
		if content[rid] != nil {
			if objects[i], err = fhir.Parse(content[rid]); err != nil {
				return false, err
			}
		}
	}
	values, err := t.ownValues(ctx, list, resourceType, base, zone, objects)
	if err != nil {
		return false, err
	}
	systems, err := t.saveSystems(ctx, values...)
	if err != nil {
		return false, err
	}
	number := map[string]int{}
	for _, p := range list {
		number[p.Code] = p.ID
	}
	batch := &pgx.Batch{}
	for _, table := range slices.Compact(slices.Sorted(maps.Values(ownTables))) { // a record that was saved since has some already
		batch.Queue(`DELETE FROM `+table+` WHERE tenant_id = $1 AND rid = ANY($2) AND param_id = ANY($3)`, t.tenant, rids, ids)
	}
	for i, rid := range rids {
		if objects[i] != nil {
			t.queueValues(batch, rid, values[i], systems, func(code string) int { return number[code] })
		}
	}
	batch.Queue(`UPDATE tenant_search_param SET position = $3 WHERE tenant_id = $1 AND param_id = ANY($2)`, t.tenant, ids, rids[len(rids)-1])
	return true, t.tx.SendBatch(ctx, batch).Close()
}

// ownValues reads what the parameters find in each record; some may be nil. A parameter that can't
// read a value is given up, because searches by it would leave out a record without saying so.
func (t *Tx) ownValues(ctx context.Context, list []*search.Param, resourceType, base string, zone *time.Location, objects []fhir.Object) ([]*search.Values, error) {
	values := make([]*search.Values, len(objects))
	for i := range values {
		values[i] = &search.Values{}
	}
	for _, p := range list {
		set, found := search.NewSet([]*search.Param{p}), slices.Clone(values)
		problem := ""
		for i, o := range objects {
			if o == nil {
				continue
			}
			v, issues := set.Extract(resourceType, o, base, zone)
			if len(issues) > 0 {
				problem = "a saved record has a value that it can't use: " + issues[0].Message
				break
			}
			found[i] = values[i].Add(v)
		}
		if problem == "" {
			values = found
		} else if _, err := t.tx.Exec(ctx, `UPDATE tenant_search_param SET status = 'failed', problem = $3 WHERE tenant_id = $1 AND param_id = $2`, t.tenant, p.ID, problem); err != nil {
			return nil, err
		}
	}
	return values, nil
}

// ownTables are where the values of each kind are.
var ownTables = map[string]string{
	string(search.Token): "idx_token", string(search.String): "idx_string", string(search.Date): "idx_date", string(search.Numeric): "idx_quantity",
	string(search.Quantity): "idx_quantity", string(search.Reference): "idx_reference", string(search.URI): "idx_uri",
}

// forgetOwn deletes the values of a parameter that was removed, and then the parameter.
func (s *Store) forgetOwn(ctx context.Context, t Tenant, id int) error {
	for more := true; more; {
		err := s.InTenant(ctx, t, Caller{AllPatients: true}, func(tx *Tx) error {
			var kind string
			err := tx.tx.QueryRow(ctx, `SELECT kind FROM tenant_search_param WHERE tenant_id = $1 AND param_id = $2 AND status = 'removed' FOR UPDATE SKIP LOCKED`, t.id, id).Scan(&kind)
			if errors.Is(err, pgx.ErrNoRows) {
				more = false // another server does it
				return nil
			} else if err != nil {
				return err
			}
			if table := ownTables[kind]; table != "" {
				tag, err := tx.tx.Exec(ctx, `DELETE FROM `+table+` WHERE ctid = ANY(ARRAY(SELECT ctid FROM `+table+` WHERE tenant_id = $1 AND param_id = $2 LIMIT 5000))`, t.id, id)
				if err != nil || tag.RowsAffected() > 0 {
					return err
				}
			}
			more = false
			_, err = tx.tx.Exec(ctx, `DELETE FROM tenant_search_param WHERE tenant_id = $1 AND param_id = $2`, t.id, id)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}
