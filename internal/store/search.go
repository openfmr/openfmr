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
	var rids, patients []int64
	for _, r := range rows {
		res.Matches = append(res.Matches, Found{q.Type, r.id, r.content})
		rids = append(rids, r.rid)
		if r.patient != nil && !slices.Contains(patients, *r.patient) {
			patients = append(patients, *r.patient)
		}
	}
	if q.Include && len(patients) > 0 {
		res.Included, err = t.include(ctx, "Patient", `rid = ANY($3)`, patients)
	}
	if q.RevInclude && len(rids) > 0 {
		res.Included, err = t.include(ctx, "Observation", `s_patient = ANY($3)`, rids)
	}
	return res, err
}

func (t *Tx) count(ctx context.Context, b *builder) (n int, err error) {
	mark := len(b.args)
	defer func() { b.args = b.args[:mark] }()
	sql := b.count()
	err = t.tx.QueryRow(ctx, sql, b.args...).Scan(&n)
	return n, err
}

func (t *Tx) include(ctx context.Context, resourceType, condition string, rids []int64) ([]Found, error) {
	rows, err := t.tx.Query(ctx, `SELECT res_type, id, content::text::bytea FROM resource
		WHERE tenant_id = $1 AND res_type = $2 AND NOT deleted AND `+condition+` ORDER BY s_patient, s_end DESC NULLS LAST, rid DESC LIMIT $4`,
		t.tenant, resourceType, rids, maxIncluded+1)
	if err != nil {
		return nil, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Found])
	if err == nil && len(found) > maxIncluded {
		err = ErrTooManyIncluded
	}
	return found, err
}

// row is one match, before it becomes part of a page.
type row struct {
	key     pgtype.Timestamptz // what the results are sorted by
	rid     int64
	id      string
	patient *int64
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
		err := t.tx.QueryRow(ctx, `SELECT rid FROM resource WHERE tenant_id = $1 AND res_type = $2 AND id = $3`,
			t.tenant, q.Type, q.After.ID).Scan(&after.rid)
		if errors.Is(err, pgx.ErrNoRows) {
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
		return x, r.Scan(&x.key, &x.rid, &x.id, &x.patient, &x.content)
	})
	if err != nil || !repeats {
		return list, err
	}

	// The same resource can match more than one code. Every branch returned enough rows,
	// so after removing repeats the first ones are still the right ones.
	seen := map[int64]int{}
	var rids []int64
	for _, x := range list {
		if _, ok := seen[x.rid]; !ok && len(rids) < s.limit {
			seen[x.rid] = len(rids)
			rids = append(rids, x.rid)
		}
	}
	rows, err = t.tx.Query(ctx, `SELECT `+b.sortColumn("r")+`, rid, id, s_patient, content::text::bytea FROM resource r
		WHERE tenant_id = $1 AND rid = ANY($2)`, t.tenant, rids)
	if err != nil {
		return nil, err
	}
	list = make([]row, len(rids))
	var x row
	_, err = pgx.ForEachRow(rows, []any{&x.key, &x.rid, &x.id, &x.patient, &x.content}, func() error {
		list[seen[x.rid]] = x
		x = row{}
		return nil
	})
	return list, err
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
