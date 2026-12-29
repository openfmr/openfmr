package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/openfmr/openfmr/internal/search"
)

// ErrTooManyIncluded means _revinclude would add more records than one answer can hold.
var ErrTooManyIncluded = errors.New("too many included records")

const maxIncluded = 1000

// MaxSearchTime is how long one search may take. Only tests change it.
//
// PostgreSQL limits each query, but a search with many conditions on linked records runs one
// query for each of them, and could keep the database busy for many times as long.
var MaxSearchTime = 30 * time.Second

// Result is one page of search results.
type Result struct {
	Matches  []Found
	Included []Found
	Total    *int           // only when it was asked for
	Next     *search.Cursor // nil on the last page
}

// Found is one resource in a search result.
type Found struct {
	Type    string
	ID      string
	Content []byte
}

// Search runs a search in this tenant. The query plans are explained under
// "Search" in docs/design/0001-storage-and-tenancy.md.
func (t *Tx) Search(ctx context.Context, q *search.Query) (*Result, error) {
	if err := t.sameOwn(q); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, MaxSearchTime)
	defer cancel()
	b, err := t.newBuilder(ctx, q)
	if err != nil {
		return nil, err
	}
	res := &Result{}
	if q.Total {
		n, err := t.count(ctx, b)
		if err != nil {
			return nil, err
		}
		res.Total = &n
	}
	if q.OnlyTotal {
		return res, nil
	}

	rows, err := t.page(ctx, b, q)
	if err != nil {
		return nil, err
	}
	if len(rows) > q.Count {
		rows = rows[:q.Count]
		last := rows[len(rows)-1]
		res.Next = &search.Cursor{ID: last.id, Key: cursorKey(last.key)}
	}
	rids := []int64{}
	seen := map[int64]bool{}
	for _, r := range rows {
		res.Matches = append(res.Matches, Found{q.Type, r.id, r.content})
		rids = append(rids, r.rid)
		seen[r.rid] = true
	}
	for _, i := range q.Includes {
		if err := t.include(ctx, res, i, q.Type, rids, seen); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func (t *Tx) count(ctx context.Context, b *builder) (n int, err error) {
	mark := len(b.args)
	defer func() { b.args = b.args[:mark] }()
	sql := b.count()
	err = t.tx.QueryRow(ctx, sql, b.args...).Scan(&n)
	return n, err
}

// includeSQL finds the resources on the other side of a link from, or to, these rows,
// which are all of one type.
func (t *Tx) includeSQL(i search.Include, resourceType string, rids []int64) (sql string, args []any) {
	args = []any{t.tenant, rids, i.Types(), maxIncluded + 1, t.paramID(i.Param.Type, i.Param.Code)}
	inColumn := i.Param.Promoted == search.PatientColumn // links to patients are in the resource row
	const columns = `SELECT rid, res_type, id, convert_to(content::text, 'UTF8') FROM resource t WHERE tenant_id = $1 AND NOT deleted AND `
	const order = ` ORDER BY res_type, s_end DESC NULLS LAST, rid DESC LIMIT $4`
	var linked string
	switch {
	case i.Back && inColumn && resourceType == "Patient":
		args = args[:4]
		return columns + `res_type = ANY($3) AND s_patient = ANY($2)` + t.includeAccess(i.Types(), &args) + order, args
	case i.Back:
		linked = `SELECT l.rid FROM resource r JOIN idx_reference l ON l.tenant_id = $1 AND l.param_id = $5 AND l.target_id = r.id AND l.target_type = r.res_type
			WHERE r.tenant_id = $1 AND r.rid = ANY($2)`
	default:
		linked = `SELECT r.rid FROM idx_reference l JOIN resource r ON r.tenant_id = $1 AND r.res_type = l.target_type AND r.id = l.target_id
			WHERE l.tenant_id = $1 AND l.param_id = $5 AND l.rid = ANY($2)`
		if inColumn {
			linked += ` UNION ALL SELECT l.s_patient FROM resource l WHERE l.tenant_id = $1 AND l.rid = ANY($2)`
		}
	}
	return columns + `res_type = ANY($3) AND rid IN (` + linked + `)` + t.includeAccess(i.Types(), &args) + order, args
}

// includeAccess leaves out included records that the caller may not see.
func (t *Tx) includeAccess(types []string, args *[]any) string {
	if !slices.ContainsFunc(types, t.access.limited) {
		return ""
	}
	return " AND (t.res_type = ANY(" + adder(args)(shared) + ") OR " + t.access.owns("t.rid", adder(args)) + ")"
}

// include adds linked resources to the answer. seen holds what is in it already.
func (t *Tx) include(ctx context.Context, res *Result, i search.Include, resourceType string, rids []int64, seen map[int64]bool) error {
	sql, args := t.includeSQL(i, resourceType, rids)
	rows, err := t.tx.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	var rid int64
	var f Found
	n := 0
	_, err = pgx.ForEachRow(rows, []any{&rid, &f.Type, &f.ID, &f.Content}, func() error {
		n++
		if !seen[rid] {
			seen[rid] = true
			res.Included = append(res.Included, f)
		}
		f = Found{}
		return nil
	})
	if err == nil && (n > maxIncluded || len(res.Included) > maxIncluded) {
		err = ErrTooManyIncluded
	}
	return err
}

// row is one match, before it becomes part of a page.
type row struct {
	key     pgtype.Timestamptz // what the results are sorted by
	rid     int64
	id      string
	content []byte
}

// page returns up to one more row than was asked for, to show whether there is a next page.
//
// Resources without a date come after all the others, whichever way the results are sorted.
// They are fetched separately, so that both parts can be read in index order.
func (t *Tx) page(ctx context.Context, b *builder, q *search.Query) ([]row, error) {
	want := q.Count + 1
	var after *position
	if q.After != nil {
		after = &position{undated: q.ByDate && q.After.Key == ""}
		var err error
		after.rid, _, err = t.find(ctx, q.Type, q.After.ID)
		if errors.Is(err, ErrNotFound) {
			return nil, &search.Error{Param: "_cursor", Message: "is not valid; use the links in the previous answer"}
		} else if err != nil {
			return nil, err
		}
		if !after.undated {
			if after.key, err = parseCursorKey(q.After.Key); err != nil {
				return nil, err
			}
		}
	}

	var rows []row
	var err error
	if after == nil || !after.undated {
		if rows, err = t.fetch(ctx, b, segment{after: after, limit: want}); err != nil {
			return nil, err
		}
		after = nil
	}
	if q.ByDate && len(rows) < want && !b.needsDate {
		more, err := t.fetch(ctx, b, segment{undated: true, after: after, limit: want - len(rows)})
		if err != nil {
			return nil, err
		}
		rows = append(rows, more...)
	}
	return rows, nil
}

// fetch reads one part of the results, without repeating any.
func (t *Tx) fetch(ctx context.Context, b *builder, s segment) ([]row, error) {
	mark := len(b.args)
	defer func() { b.args = b.args[:mark] }()
	sql, repeats := b.selectRows(s)
	if sql == "" {
		return nil, nil
	}
	rows, err := t.tx.Query(ctx, sql, b.args...)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (x row, err error) {
		if repeats {
			return x, r.Scan(&x.key, &x.rid)
		}
		return x, r.Scan(&x.key, &x.rid, &x.id, &x.content)
	})
	if err != nil || !repeats {
		return list, err
	}

	// The same resource can match more than one code. Every branch returned enough rows,
	// so after removing repeats the first ones are still the right ones.
	var rids []int64
	for _, x := range list {
		if !slices.Contains(rids, x.rid) && len(rids) < s.limit {
			rids = append(rids, x.rid)
		}
	}
	return t.fetchRows(ctx, b, rids)
}

// fetchRows reads the rows of an earlier query, in the same order. It checks access again,
// because a record may have moved to another patient since then.
func (t *Tx) fetchRows(ctx context.Context, b *builder, rids []int64) ([]row, error) {
	args := []any{t.tenant, rids}
	where := ""
	if t.access.limited(b.typ) {
		where = " AND " + t.access.owns("r.rid", adder(&args))
	}
	rows, err := t.tx.Query(ctx, `SELECT `+b.sortColumn("r")+`, r.rid, r.id, convert_to(r.content::text, 'UTF8') FROM resource r
		WHERE r.tenant_id = $1 AND r.rid = ANY($2)`+where, args...)
	if err != nil {
		return nil, err
	}
	list := make([]row, len(rids))
	var x row
	_, err = pgx.ForEachRow(rows, []any{&x.key, &x.rid, &x.id, &x.content}, func() error {
		list[slices.Index(rids, x.rid)] = x
		x = row{}
		return nil
	})
	return slices.DeleteFunc(list, func(x row) bool { return x.rid == 0 }), err
}

func cursorKey(k pgtype.Timestamptz) string {
	switch {
	case !k.Valid:
		return ""
	case k.InfinityModifier != pgtype.Finite:
		return k.InfinityModifier.String()
	}
	return k.Time.UTC().Format(time.RFC3339Nano)
}

func parseCursorKey(s string) (pgtype.Timestamptz, error) {
	switch s {
	case "infinity":
		return pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}, nil
	case "-infinity":
		return pgtype.Timestamptz{InfinityModifier: pgtype.NegativeInfinity, Valid: true}, nil
	}
	at, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return pgtype.Timestamptz{}, &search.Error{Param: "_cursor", Message: "is not valid; use the links in the previous answer"}
	}
	return pgtype.Timestamptz{Time: at, Valid: true}, nil
}
