package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
)

// searchParams holds the numbers that stand for search parameters in the index tables.
type searchParams struct{ ids map[string]int }

func (s *searchParams) id(resourceType, code string) int { return s.ids[resourceType+"."+code] }

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// loadSearchParams refuses to continue unless every parameter is ready to use.
// Searching a half-built index would silently leave out records.
func loadSearchParams(ctx context.Context, q querier) (*searchParams, error) {
	saved, err := savedParams(ctx, q)
	if err != nil {
		return nil, err
	}
	s := &searchParams{ids: map[string]int{}}
	for _, typ := range fhir.Types {
		for _, p := range search.Params(typ) {
			old := saved[typ+"."+p.Code]
			if old.id == 0 || old.definition != definition(p) || old.status != "active" {
				return nil, fmt.Errorf("search parameter %s.%s is not ready; run \"openfmr migrate\"", typ, p.Code)
			}
			s.ids[typ+"."+p.Code] = old.id
		}
	}
	return s, nil
}

type savedParam struct {
	id                 int
	definition, status string
}

func definition(p *search.Param) string {
	return strings.Join([]string{string(p.Kind), p.Expression(), string(p.Promoted), strings.Join(p.Expands, ",")}, "\n")
}

func savedParams(ctx context.Context, q querier) (map[string]savedParam, error) {
	rows, err := q.Query(ctx, `SELECT res_type || '.' || code, param_id, status,
		concat_ws(E'\n', kind, expression, coalesce(promoted_as, ''), coalesce(array_to_string(expands_to, ','), '')) FROM search_param`)
	if err != nil {
		return nil, err
	}
	saved := map[string]savedParam{}
	var name string
	var p savedParam
	_, err = pgx.ForEachRow(rows, []any{&name, &p.id, &p.status, &p.definition}, func() error { saved[name] = p; return nil })
	return saved, err
}

// PrepareSearch saves the search parameters this program knows and indexes existing resources
// again where a parameter is new or has changed. The connection must be the owner role, and
// no server may be running, because an older one would save resources without the new values.
//
// publicURL is the address clients use. It is needed only when there are resources to index.
func PrepareSearch(ctx context.Context, conn *pgx.Conn, publicURL string, report func(string)) error {
	// This version may be able to use more, or less, of what packages have.
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := lockPackages(ctx, tx); err != nil {
			return err
		}
		return refreshAllTenants(ctx, tx)
	})
	if err != nil {
		return err
	}
	saved, err := savedParams(ctx, conn)
	if err != nil {
		return err
	}
	batch := &pgx.Batch{}
	var rebuild []string
	for _, typ := range fhir.Types {
		var codes []string
		changed := false
		for _, p := range search.Params(typ) {
			codes = append(codes, p.Code)
			old := saved[typ+"."+p.Code]
			if old.id != 0 && old.definition == definition(p) && old.status == "active" {
				continue
			}
			changed = true
			batch.Queue(`
				INSERT INTO search_param (res_type, code, kind, expression, promoted_as, expands_to, status)
				VALUES ($1, $2, $3, $4, nullif($5, ''), $6, 'building')
				ON CONFLICT (res_type, code) DO UPDATE SET kind = excluded.kind, expression = excluded.expression,
					promoted_as = excluded.promoted_as, expands_to = excluded.expands_to, status = 'building'`,
				typ, p.Code, string(p.Kind), p.Expression(), string(p.Promoted), p.Expands)
		}
		batch.Queue(`UPDATE search_param SET status = 'retired' WHERE res_type = $1 AND code <> ALL($2)`, typ, codes)
		if changed {
			rebuild = append(rebuild, typ)
		}
	}
	if err := conn.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	for _, typ := range rebuild {
		n, err := reindex(ctx, conn, typ, publicURL)
		if err != nil {
			return fmt.Errorf("index %s: %w", typ, err)
		}
		if n > 0 {
			report(fmt.Sprintf("indexed %d %s records for search", n, typ))
		}
	}
	if _, err = conn.Exec(ctx, `UPDATE search_param SET status = 'active' WHERE status = 'building'`); err != nil {
		return err
	}
	return nil
}

// reindex works in small transactions, so it can be stopped and run again.
func reindex(ctx context.Context, conn *pgx.Conn, resourceType, publicURL string) (total int, err error) {
	saved, err := savedParams(ctx, conn)
	if err != nil {
		return 0, err
	}
	params := &searchParams{ids: map[string]int{}}
	for name, p := range saved {
		params.ids[name] = p.id
	}
	rows, err := conn.Query(ctx, `SELECT tenant_id, slug, timezone FROM tenant ORDER BY tenant_id`)
	if err != nil {
		return 0, err
	}
	type tenant struct {
		ID         int
		Slug, Zone string
	}
	tenants, err := pgx.CollectRows(rows, pgx.RowToStructByPos[tenant])
	if err != nil {
		return 0, err
	}
	for _, tn := range tenants {
		zone, err := time.LoadLocation(tn.Zone)
		if err != nil {
			return total, fmt.Errorf("tenant %s: %w", tn.Slug, err)
		}
		base := tenantBase(publicURL, tn.Slug)
		for last, more := int64(0), true; more; {
			err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1::int::text, true)`, tn.ID); err != nil {
					return err
				}
				t := &Tx{tx: tx, tenant: tn.ID, params: params, access: access{all: true}}
				var err error
				if t.own, err = loadOwn(ctx, tx, tn.ID); err != nil {
					return err
				}
				n, err := t.reindexSome(ctx, resourceType, base, zone, &last, false)
				total, more = total+n, n > 0
				return err
			})
			if err != nil {
				return total, fmt.Errorf("tenant %s: %w", tn.Slug, err)
			}
		}
	}
	return total, nil
}

// reindexSome indexes the next records after last. New ones have no rows in the index tables yet.
func (t *Tx) reindexSome(ctx context.Context, resourceType, base string, zone *time.Location, last *int64, isNew bool) (int, error) {
	rows, err := t.tx.Query(ctx, `SELECT rid, id, content::text, last_updated FROM resource
		WHERE tenant_id = $1 AND res_type = $2 AND rid > $3 AND NOT deleted ORDER BY rid LIMIT 200 FOR UPDATE`,
		t.tenant, resourceType, *last)
	if err != nil {
		return 0, err
	}
	type row struct {
		RID     int64
		ID      string
		Content []byte
		Saved   time.Time
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		return 0, err
	}
	if len(list) > 0 && strings.HasPrefix(base, "/") {
		// Without it, full addresses of patients on this server would look like someone else's,
		// and searches would silently miss those records.
		return 0, errors.New("existing records must be indexed again, which needs the server's address: set OPENFMR_PUBLIC_URL")
	}
	// Everything is asked for and saved together, because a trip to the database for every record is slow.
	values, objects := make([]*search.Values, len(list)), make([]fhir.Object, len(list))
	var ids []string
	for i, r := range list {
		*last = r.RID
		o, err := fhir.Parse(r.Content)
		if err != nil {
			return 0, fmt.Errorf("%s/%s: %w", resourceType, r.ID, err)
		}
		v, issues := search.Extract(resourceType, o, base, zone)
		if len(issues) > 0 {
			return 0, fmt.Errorf("%s/%s: %s", resourceType, r.ID, issues[0].Message)
		}
		values[i], objects[i], ids = v, o, append(append(ids, v.Compartment...), v.Patient)
	}
	own, err := t.ownValues(ctx, t.SearchSet().Own(resourceType), resourceType, base, zone, objects)
	if err != nil {
		return 0, err
	}
	for i := range values {
		values[i] = values[i].Add(own[i])
	}
	slices.Sort(ids)
	patients, err := t.patientRows(ctx, slices.Compact(ids))
	if err != nil {
		return 0, err
	}
	systems, err := t.saveSystems(ctx, values...)
	if err != nil {
		return 0, err
	}
	batch := &pgx.Batch{}
	for i, r := range list {
		x := newIndexer(values[i], systems, patients)
		batch.Queue(`UPDATE resource SET `+setColumns+` WHERE tenant_id = $1 AND rid = $2`, append([]any{t.tenant, r.RID}, x.args()...)...)
		if !isNew {
			t.queueClear(batch, r.RID)
		}
		t.queueIndex(batch, r.RID, resourceType, x)
		t.queueLinks(batch, r.RID, resourceType, x, r.Saved, isNew)
		// The rules for reading the current version and for reading it from history must agree.
		batch.Queue(`UPDATE resource_version v SET patients = $3 FROM resource r
			WHERE r.tenant_id = $1 AND r.rid = $2 AND v.tenant_id = $1 AND v.rid = $2 AND v.version_id = r.version_id`,
			t.tenant, r.RID, x.compartment(resourceType, r.RID))
	}
	if err := t.tx.SendBatch(ctx, batch).Close(); err != nil {
		return 0, err
	}
	return len(list), nil
}

// patientRows finds the row numbers of patients that the caller may reach, including deleted ones.
func (t *Tx) patientRows(ctx context.Context, ids []string) (map[string]int64, error) {
	found := map[string]int64{}
	args := []any{t.tenant, ids}
	rows, err := t.tx.Query(ctx, `SELECT r.id, r.rid FROM resource r WHERE r.tenant_id = $1 AND r.res_type = 'Patient' AND r.id = ANY($2)`+
		t.access.onlyPatients(adder(&args)), args...)
	if err != nil {
		return nil, err
	}
	var id string
	var rid int64
	_, err = pgx.ForEachRow(rows, []any{&id, &rid}, func() error { found[id] = rid; return nil })
	return found, err
}
