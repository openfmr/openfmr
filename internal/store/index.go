package store

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/openfmr/openfmr/internal/search"
)

// wide is how long a date range can be before it needs separate treatment in a search.
const wide = 48 * time.Hour

// columns are the promoted search values, kept in the resource row itself.
type columns struct {
	patient    *int64
	system     *int
	code       *string
	start, end *pgtype.Timestamptz
	wide       bool
	low, high  *float64
}

// setColumns is the part of an UPDATE that saves columns, starting at $3.
const setColumns = `s_patient = $3, s_system = $4, s_code = $5, s_start = $6, s_end = $7, s_wide = $8, s_low = $9, s_high = $10`

func (c columns) args() []any {
	return []any{c.patient, c.system, c.code, c.start, c.end, c.wide, c.low, c.high}
}

// indexer holds what is needed to save the search values of one resource.
type indexer struct {
	columns
	values   *search.Values
	systems  map[string]int
	patients map[string]int64 // row numbers of the patients it refers to
}

func (t *Tx) prepareIndexer(ctx context.Context, v *search.Values, patients map[string]int64) (*indexer, error) {
	systems, err := t.saveSystems(ctx, v)
	if err != nil {
		return nil, err
	}
	return newIndexer(v, systems, patients), nil
}

func newIndexer(v *search.Values, systems map[string]int, patients map[string]int64) *indexer {
	x := &indexer{values: v, systems: systems, patients: patients}
	if n, ok := patients[v.Patient]; ok {
		x.patient = &n
	}
	if v.When != nil {
		start, end := timestamps(*v.When)
		x.start, x.end = &start, &end
		x.wide = v.When.Low.IsZero() || v.When.High.IsZero() || v.When.High.Sub(v.When.Low) > wide
	}
	if v.Amount != nil {
		low, high := floats(*v.Amount)
		x.low, x.high = &low, &high
	}
	if len(v.Codes) > 0 {
		n := systems[v.Codes[0].System]
		x.system, x.code = &n, &v.Codes[0].Code
	}
	return x
}

// clearIndex removes a resource's rows from the index tables.
func (t *Tx) clearIndex(ctx context.Context, rid int64) error {
	batch := &pgx.Batch{}
	t.queueClear(batch, rid)
	return t.tx.SendBatch(ctx, batch).Close()
}

func (t *Tx) queueClear(batch *pgx.Batch, rid int64) {
	for _, table := range []string{"resource_extra_code", "resource_compartment", "idx_token", "idx_string",
		"idx_date", "idx_quantity", "idx_reference", "idx_uri"} {
		batch.Queue(`DELETE FROM `+table+` WHERE tenant_id = $1 AND rid = $2`, t.tenant, rid)
	}
}

// compartment returns the row numbers of the patients whose record this resource is part of.
func (x *indexer) compartment(resourceType string, rid int64) []int64 {
	list := []int64{}
	if resourceType == "Patient" {
		list = append(list, rid)
	}
	for _, id := range x.values.Compartment {
		if n, ok := x.patients[id]; ok && !slices.Contains(list, n) {
			list = append(list, n)
		}
	}
	return list
}

// saveIndex adds a resource's rows to the index tables.
func (t *Tx) saveIndex(ctx context.Context, rid int64, resourceType string, x *indexer, saved time.Time, isNew bool) error {
	batch := &pgx.Batch{}
	t.queueIndex(batch, rid, resourceType, x)
	t.queueLinks(batch, rid, resourceType, x, saved, isNew)
	if batch.Len() == 0 {
		return nil
	}
	return t.tx.SendBatch(ctx, batch).Close()
}

func (t *Tx) queueIndex(batch *pgx.Batch, rid int64, resourceType string, x *indexer) {
	v, systems := x.values, x.systems
	for i, c := range v.Codes {
		if i == 0 {
			continue // in the resource row
		}
		repeated := slices.ContainsFunc(v.Codes[:i], func(o search.TokenValue) bool { return o.Code == c.Code })
		batch.Queue(`INSERT INTO resource_extra_code (tenant_id, rid, res_type, system, code, repeated,
				s_patient, s_start, s_end, s_wide, s_low, s_high)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			t.tenant, rid, resourceType, systems[c.System], c.Code, repeated, x.patient, x.start, x.end, x.wide, x.low, x.high)
	}

	if compartment := x.compartment(resourceType, rid); len(compartment) > 0 {
		batch.Queue(`INSERT INTO resource_compartment (tenant_id, patient_rid, rid) SELECT $1, p, $2 FROM unnest($3::bigint[]) p`,
			t.tenant, rid, compartment)
	}
	t.queueValues(batch, rid, v, systems, func(code string) int { return t.paramID(resourceType, code) })
}

// queueValues saves the values that have tables of their own. param returns the number of a parameter.
func (t *Tx) queueValues(batch *pgx.Batch, rid int64, v *search.Values, systems map[string]int, param func(code string) int) {
	for _, x := range v.Tokens {
		batch.Queue(`INSERT INTO idx_token (tenant_id, rid, param_id, system, code, part) VALUES ($1, $2, $3, $4, $5, $6)`,
			t.tenant, rid, param(x.Param), systems[x.System], x.Code, x.Part)
	}
	for _, x := range v.Strings {
		batch.Queue(`INSERT INTO idx_string (tenant_id, rid, param_id, norm, exact) VALUES ($1, $2, $3, $4, $5)`,
			t.tenant, rid, param(x.Param), x.Norm, x.Exact)
	}
	for _, x := range v.Dates {
		s, e := timestamps(x.Range)
		batch.Queue(`INSERT INTO idx_date (tenant_id, rid, param_id, low, high) VALUES ($1, $2, $3, $4, $5)`,
			t.tenant, rid, param(x.Param), s, e)
	}
	for _, x := range v.Quantities {
		l, h := floats(x)
		batch.Queue(`INSERT INTO idx_quantity (tenant_id, rid, param_id, system, code, low, high, exact_low, exact_high, part)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::text::numeric, $9::text::numeric, $10)`,
			t.tenant, rid, param(x.Param), systems[x.System], x.Unit, l, h, exact(x.Low, "-Infinity"), exact(x.High, "Infinity"), x.Part)
	}
	for _, x := range v.References {
		batch.Queue(`INSERT INTO idx_reference (tenant_id, rid, param_id, target_type, target_id, target_url, part)
			VALUES ($1, $2, $3, nullif($4, ''), nullif($5, ''), nullif($6, ''), $7)`,
			t.tenant, rid, param(x.Param), x.Type, x.ID, x.URL, x.Part)
	}
	for _, x := range v.URIs {
		batch.Queue(`INSERT INTO idx_uri (tenant_id, rid, param_id, uri) VALUES ($1, $2, $3, $4)`,
			t.tenant, rid, param(x.Param), x.URI)
	}
}

// saveSystems returns the number of every code system in the values, adding new ones.
func (t *Tx) saveSystems(ctx context.Context, values ...*search.Values) (map[string]int, error) {
	var uris []string
	for _, v := range values {
		for _, x := range slices.Concat(v.Tokens, v.Codes) {
			uris = append(uris, x.System)
		}
		for _, x := range v.Quantities {
			uris = append(uris, x.System)
		}
	}
	slices.Sort(uris)
	uris = slices.Compact(uris)
	found, err := t.findSystems(ctx, uris)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, uri := range uris {
		if _, ok := found[uri]; !ok {
			missing = append(missing, uri)
		}
	}
	if len(missing) == 0 {
		return found, nil
	}
	// They are sorted, so that two transactions can't wait for each other.
	if _, err := t.tx.Exec(ctx, `INSERT INTO search_system (tenant_id, uri) SELECT $1, u FROM unnest($2::text[]) WITH ORDINALITY x(u, n)
		ORDER BY n ON CONFLICT DO NOTHING`, t.tenant, missing); err != nil {
		return nil, err
	}
	return t.findSystems(ctx, uris)
}

// findSystems returns the numbers of the code systems that are known. No system is 0.
func (t *Tx) findSystems(ctx context.Context, uris []string) (map[string]int, error) {
	found := map[string]int{"": 0}
	uris = slices.DeleteFunc(slices.Clone(uris), func(s string) bool { return s == "" })
	if len(uris) == 0 {
		return found, nil
	}
	rows, err := t.tx.Query(ctx, `SELECT uri, system_id FROM search_system WHERE tenant_id = $1 AND uri = ANY($2)`, t.tenant, uris)
	if err != nil {
		return nil, err
	}
	var uri string
	var id int
	_, err = pgx.ForEachRow(rows, []any{&uri, &id}, func() error { found[uri] = id; return nil })
	return found, err
}

// timestamps turns an open beginning or end into PostgreSQL's infinity.
func timestamps(r search.Range) (low, high pgtype.Timestamptz) {
	low = pgtype.Timestamptz{Time: r.Low, Valid: true}
	high = pgtype.Timestamptz{Time: r.High, Valid: true}
	if r.Low.IsZero() {
		low = pgtype.Timestamptz{InfinityModifier: pgtype.NegativeInfinity, Valid: true}
	}
	if r.High.IsZero() {
		high = pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}
	}
	return low, high
}

// floats returns the limits of an amount, rounded outwards.
func floats(q search.QuantityValue) (low, high float64) {
	low, high = math.Inf(-1), math.Inf(1)
	if q.Low != nil {
		low = search.Below(q.Low.Float())
	}
	if q.High != nil {
		high = search.Above(q.High.Float())
	}
	return low, high
}

func exact(n *search.Number, missing string) string {
	if n == nil {
		return missing
	}
	return n.String()
}
