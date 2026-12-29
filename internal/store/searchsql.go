package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/openfmr/openfmr/internal/search"
)

// builder writes the SQL for one search. Every value from the request goes in args, never in the SQL.
//
// With row-level security, PostgreSQL only uses an index for operators it knows to be leakproof.
// So quantities are compared as float8 before the exact check, and the start of a
// name is matched with a range instead of LIKE.
type builder struct {
	tx       *Tx
	q        *search.Query
	args     []any  // $1 is the tenant and $2 the resource type
	typ      string // the resource type in $2
	systems  map[string]int
	patients map[string]int64
	linked   map[*search.Clause][]matches // for conditions on linked records
	links    int                          // the number of names used for linked records
	each     bool                         // the conditions are for one known record, not to find records

	driver    *search.Clause   // the condition on the promoted code that leads the search, if any
	rest      []*search.Clause // the other conditions
	latest    *time.Time       // no match starts after this, if known
	needsDate bool             // resources without a date can't match
}

func (t *Tx) newBuilder(ctx context.Context, q *search.Query) (*builder, error) {
	b := &builder{tx: t, q: q, typ: q.Type, args: []any{t.tenant, q.Type}, linked: map[*search.Clause][]matches{}}
	var systems, patients []string
	var collect func(c *search.Clause)
	collect = func(c *search.Clause) {
		for _, v := range c.Values {
			if v.System != nil {
				systems = append(systems, *v.System)
			}
			if c.Param.Kind == search.Reference && v.RefID != "" {
				patients = append(patients, v.RefID)
			}
		}
		for _, all := range c.Any {
			for i := range all {
				collect(&all[i])
			}
		}
		if c.Link != nil {
			for i := range c.Link.To {
				collect(&c.Link.To[i].Clause)
			}
		}
	}
	onePatient := false
	for i := range q.Clauses {
		c := &q.Clauses[i]
		collect(c)
		if c.Missing == nil && c.Param.Promoted == search.PatientColumn && len(c.Values) == 1 && c.Values[0].RefType == "Patient" {
			onePatient = true
		}
		if c.Param.Promoted == search.DateColumn && c.Missing == nil {
			b.needsDate = true
			if at, ok := latest(c.Values); ok && (b.latest == nil || at.Before(*b.latest)) {
				b.latest = &at
			}
		}
		if b.driver == nil && leads(c) && q.ByDate {
			b.driver = c
		} else {
			b.rest = append(b.rest, c)
		}
	}
	if onePatient || !q.ByDate {
		b.latest = nil // reading that patient's records is already quick
	}
	var err error
	if b.systems, err = t.findSystems(ctx, systems); err != nil {
		return nil, err
	}
	if b.patients, err = t.patientRows(ctx, patients); err != nil {
		return nil, err
	}
	for i := range q.Clauses {
		if err := b.resolve(ctx, &q.Clauses[i]); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// leads reports whether a condition can be answered from the indexes on the promoted code.
func leads(c *search.Clause) bool {
	return c.Param.Promoted == search.CodeColumn && !c.Not && c.Missing == nil &&
		!slices.ContainsFunc(c.Values, func(v search.Value) bool { return v.Code == "" })
}

// latest returns the end of the period in which every match must have started.
func latest(values []search.Value) (at time.Time, ok bool) {
	for _, v := range values {
		var end time.Time
		switch v.Prefix {
		case "eq", "le", "ap":
			end = v.When.High
		case "lt", "eb":
			end = v.When.Low
		default:
			return at, false
		}
		if end.After(at) {
			at = end
		}
	}
	return at, true
}

// access returns a condition that leaves out the records that the caller may not see, or nothing
// if there is no limit. It must be part of every query that finds records, linked ones too.
func (b *builder) access(resourceType, alias string) string {
	a := &b.tx.access
	if !a.limited(resourceType) {
		return ""
	}
	if resourceType == "Patient" { // belongs to itself only
		return " AND " + a.reaches(alias+".rid", b.arg)
	}
	if !search.BelongsToPatients(resourceType) {
		return " AND false"
	}
	sql := " AND " + a.owns(alias+".rid", b.arg)
	if !a.many && !b.each {
		// The same thing in a form that PostgreSQL can start from, when that reads fewer rows.
		sql = " AND " + alias + ".rid IN (SELECT c.rid FROM resource_compartment c WHERE c.tenant_id = $1 AND " +
			a.reaches("c.patient_rid", b.arg) + ")" + sql
	}
	return sql
}

func (b *builder) arg(v any) string {
	b.args = append(b.args, v)
	return fmt.Sprintf("$%d", len(b.args))
}

// segment is a part of the sorted results.
type segment struct {
	undated bool      // only resources without a date
	after   *position // continue after this place
	limit   int
}

type position struct {
	undated bool
	key     pgtype.Timestamptz
	rid     int64
}

func (b *builder) sortColumn(alias string) string {
	if b.q.ByDate {
		return alias + ".s_end"
	}
	return alias + ".last_updated"
}

func (b *builder) order(key, rid string) string {
	// These match the indexes exactly, forwards or backwards. Where NULLs would go matters
	// for that, even though a segment never mixes them with other values.
	switch {
	case b.q.ByDate && b.q.Ascending:
		return " ORDER BY " + key + " ASC NULLS FIRST, " + rid + " ASC"
	case b.q.ByDate:
		return " ORDER BY " + key + " DESC NULLS LAST, " + rid + " DESC"
	case b.q.Ascending:
		return " ORDER BY " + key + " ASC, " + rid + " ASC"
	}
	return " ORDER BY " + key + " DESC, " + rid + " DESC"
}

// selectRows returns the SQL for one segment. When repeats is true the rows only have
// a key and a row number, and the same resource may appear more than once.
// The SQL is empty when nothing can match.
//
// Codes are read from two tables at once: the first code of a resource is in resource, and the
// others in resource_extra_code. Each branch is sorted and limited, and PostgreSQL merges them.
func (b *builder) selectRows(s segment) (sql string, repeats bool) {
	limit := b.arg(s.limit)
	var branches []string
	repeats = b.driver != nil && len(b.driver.Values) > 1

	// Long periods may start long before they end. When only the start is limited they are
	// read separately, so that the others can use the index on the end.
	splits := []string{""}
	if b.latest != nil && !s.undated {
		splits = []string{" AND NOT @.s_wide AND @.s_end <= " + b.arg(b.latest.Add(wide)), " AND @.s_wide"}
	}
	add := func(alias, table, lead string) {
		where := lead
		for _, c := range b.rest {
			where += " AND " + b.clause(c, alias)
		}
		where += b.within(s, alias) + b.access(b.typ, alias)
		for _, split := range splits {
			from := " FROM " + table + " " + alias + " WHERE " + alias + ".tenant_id = $1 AND " + alias + ".res_type = $2" +
				where + strings.ReplaceAll(split, "@", alias) + b.order(b.sortColumn(alias), alias+".rid") + " LIMIT " + limit
			switch {
			case repeats:
				branches = append(branches, "SELECT "+b.sortColumn(alias)+" AS key, "+alias+".rid"+from)
			case alias == "x":
				// Only fetch the resource for rows that reach the page.
				branches = append(branches, "SELECT x.key, x.rid, r.id, r.content FROM (SELECT x.s_end AS key, x.rid"+from+") x"+
					" JOIN LATERAL (SELECT id, convert_to(content::text, 'UTF8') AS content FROM resource r WHERE r.tenant_id = $1 AND r.rid = x.rid LIMIT 1) r ON true"+
					b.order("x.key", "x.rid"))
			default:
				branches = append(branches, "SELECT "+b.sortColumn(alias)+" AS key, r.rid, r.id, convert_to(r.content::text, 'UTF8') AS content"+from)
			}
		}
	}

	if b.driver == nil {
		add("r", "resource", " AND NOT r.deleted")
	} else {
		for _, v := range b.driver.Values {
			main, extra, ok := b.lead(v, "r", "x")
			if !ok {
				continue
			}
			add("r", "resource", main)
			add("x", "resource_extra_code", extra)
		}
	}
	switch len(branches) {
	case 0:
		return "", false
	case 1:
		return branches[0], repeats
	}
	sql = "SELECT * FROM ((" + strings.Join(branches, ") UNION ALL (") + ")) u" + b.order("key", "rid")
	if !repeats {
		sql += " LIMIT " + limit
	}
	return sql, repeats
}

// lead returns the conditions on the two tables that hold promoted codes, which are named r and x.
// It is false when nothing can match.
func (b *builder) lead(v search.Value, r, x string) (main, extra string, ok bool) {
	id, ok := b.system(v)
	if !ok {
		return "", "", false
	}
	code := b.arg(v.Code)
	main, extra = " AND NOT "+r+".deleted AND "+r+".s_code = "+code, " AND "+x+".code = "+code
	if v.System == nil {
		return main, extra + " AND NOT " + x + ".repeated", true
	}
	system := b.arg(id)
	return main + " AND " + r + ".s_system = " + system, extra + " AND " + x + ".system = " + system, true
}

// typeArg returns the argument that holds a resource type.
func (b *builder) typeArg(typ string) string {
	if typ == b.typ {
		return "$2"
	}
	return b.arg(typ)
}

// within limits a branch to a segment.
func (b *builder) within(s segment, alias string) string {
	where := ""
	if b.q.ByDate && s.undated {
		where = " AND " + alias + ".s_end IS NULL"
	} else if b.q.ByDate {
		where = " AND " + alias + ".s_end IS NOT NULL"
	}
	if s.after == nil {
		return where
	}
	than := " < "
	if b.q.Ascending {
		than = " > "
	}
	if s.undated {
		return where + " AND " + alias + ".rid" + than + b.arg(s.after.rid)
	}
	return where + " AND (" + b.sortColumn(alias) + ", " + alias + ".rid)" + than + "(" + b.arg(s.after.key) + "::timestamptz, " + b.arg(s.after.rid) + "::bigint)"
}

func (b *builder) count() string {
	where := ""
	clauses := b.rest
	if b.driver != nil {
		clauses = append([]*search.Clause{b.driver}, clauses...)
	}
	for _, c := range clauses {
		where += " AND " + b.clause(c, "r")
	}
	return "SELECT count(*) FROM resource r WHERE r.tenant_id = $1 AND r.res_type = $2 AND NOT r.deleted" + where + b.access(b.typ, "r")
}

// clause returns one condition. alias is "x" for resource_extra_code, which repeats the
// promoted columns, and otherwise a name for the resource table.
func (b *builder) clause(c *search.Clause, alias string) string {
	p := c.Param
	if c.Link != nil {
		return b.link(c, alias)
	}
	if c.Any != nil {
		return b.composite(c, alias)
	}
	if p.Code == "_id" || p.Code == "_lastUpdated" {
		if alias == "x" {
			return "EXISTS (SELECT 1 FROM resource r WHERE r.tenant_id = $1 AND r.rid = " + alias + ".rid AND " + b.clause(c, "r") + ")"
		}
		if p.Code == "_lastUpdated" {
			return b.dates(c.Values, alias+".last_updated", alias+".last_updated")
		}
		var ids []string
		for _, v := range c.Values {
			ids = append(ids, v.Code)
		}
		return not(c.Not) + alias + ".id = ANY(" + b.arg(ids) + ")"
	}
	if c.Missing != nil {
		return not(*c.Missing) + b.present(p, alias)
	}

	switch p.Promoted {
	case search.PatientColumn:
		return b.patient(c, alias)
	case search.DateColumn:
		return b.dates(c.Values, alias+".s_start", alias+".s_end")
	case search.ValueColumn:
		// The columns narrow the search; the exact numbers and units are in idx_quantity.
		var near []string
		for _, v := range c.Values {
			near = append(near, b.near(v, alias+".s_low", alias+".s_high"))
		}
		return "(" + strings.Join(near, " OR ") + ") AND " + b.exists(p, alias, b.quantities(c.Values))
	}

	switch p.Kind {
	case search.Token:
		return not(c.Not) + b.tokens(p, alias, c.Values)
	case search.String:
		return b.exists(p, alias, b.strings(c.Values))
	case search.Date:
		return b.exists(p, alias, b.dates(c.Values, "i.low", "i.high"))
	case search.Quantity, search.Numeric:
		return b.exists(p, alias, b.quantities(c.Values))
	case search.Reference:
		return b.exists(p, alias, b.references(c.Values))
	default:
		var uris []string
		for _, v := range c.Values {
			uris = append(uris, v.URL)
		}
		return b.exists(p, alias, "i.uri = ANY("+b.arg(uris)+")")
	}
}

// composite matches resources that meet all the conditions of one list. Conditions on a repeated
// element, such as a component, must be met by the same one.
func (b *builder) composite(c *search.Clause, alias string) string {
	var any, rows []string
	for _, all := range c.Any {
		var plain []*search.Clause
		var from string // the elements that match
		for i := range all {
			p := &all[i]
			if p.Param.Element == "" {
				plain = append(plain, p)
				continue
			}
			set := "(SELECT i.rid, i.part FROM " + indexTables[p.Param.Kind] + " i WHERE i.tenant_id = $1 AND " + b.param(p.Param) + " AND " + b.values(p) + ")"
			if from == "" {
				from = set + " e"
			} else {
				n := fmt.Sprintf("e%d", i)
				from += " JOIN " + set + " " + n + " ON " + n + ".rid = e.rid AND " + n + ".part = e.part"
			}
		}
		and := func(alias string) (where string) {
			for _, p := range plain {
				where += " AND " + b.clause(p, alias)
			}
			return where
		}
		switch {
		case b.each && from == "":
			any = append(any, "(true"+and(alias)+")")
		case b.each:
			any = append(any, "(EXISTS (SELECT 1 FROM "+from+" WHERE e.rid = "+alias+".rid)"+and(alias)+")")
		case from != "":
			rows = append(rows, "SELECT e.rid FROM "+from+" WHERE true"+and("e"))
		case leads(plain[0]):
			main, extra, ok := b.lead(plain[0].Values[0], "r", "x")
			if !ok {
				continue
			}
			plain = plain[1:]
			typ := b.typeArg(c.Param.Type)
			rows = append(rows, "SELECT r.rid FROM resource r WHERE r.tenant_id = $1 AND r.res_type = "+typ+main+and("r"),
				"SELECT x.rid FROM resource_extra_code x WHERE x.tenant_id = $1 AND x.res_type = "+typ+extra+and("x"))
		default:
			rows = append(rows, "SELECT r.rid FROM resource r WHERE r.tenant_id = $1 AND r.res_type = "+b.typeArg(c.Param.Type)+" AND NOT r.deleted"+and("r"))
		}
	}
	switch {
	case len(any) > 0:
		return "(" + strings.Join(any, " OR ") + ")"
	case len(rows) > 0:
		// MATERIALIZED makes PostgreSQL find these once. Without statistics, as after a first import,
		// it would find them again for every record.
		return alias + ".rid IN (WITH found AS MATERIALIZED (" + strings.Join(rows, " UNION ALL ") + ") SELECT rid FROM found)"
	}
	return "false"
}

// values returns the condition on a row, named i, of the index table for a parameter.
func (b *builder) values(c *search.Clause) string {
	switch c.Param.Kind {
	case search.Token:
		return b.codes(c.Values, "i.code", "i.system")
	case search.Reference:
		return b.references(c.Values)
	}
	return b.quantities(c.Values)
}

func not(yes bool) string {
	if yes {
		return "NOT "
	}
	return ""
}

var indexTables = map[search.Kind]string{
	search.Token: "idx_token", search.String: "idx_string", search.Date: "idx_date",
	search.Quantity: "idx_quantity", search.Numeric: "idx_quantity", search.Reference: "idx_reference", search.URI: "idx_uri",
}

// exists matches resources with a row in an index table.
func (b *builder) exists(p *search.Param, alias, condition string) string {
	return "EXISTS (SELECT 1 FROM " + indexTables[p.Kind] + " i WHERE i.tenant_id = $1 AND i.rid = " + alias + ".rid AND " +
		b.param(p) + " AND " + condition + ")"
}

func (b *builder) param(p *search.Param) string {
	if len(p.Expands) == 0 {
		return "i.param_id = " + b.arg(b.tx.params.id(p.Type, p.Code))
	}
	var ids []int
	for _, code := range p.Expands {
		ids = append(ids, b.tx.params.id(p.Type, code))
	}
	return "i.param_id = ANY(" + b.arg(ids) + ")"
}

// present matches resources that have any value for a parameter.
func (b *builder) present(p *search.Param, alias string) string {
	switch p.Promoted {
	case search.PatientColumn:
		return "(" + alias + ".s_patient IS NOT NULL OR " + b.exists(p, alias, "true") + ")"
	case search.CodeColumn:
		if alias == "x" {
			return "true"
		}
		return "(" + alias + ".s_code IS NOT NULL)"
	case search.DateColumn:
		return "(" + alias + ".s_end IS NOT NULL)"
	case search.ValueColumn:
		return "(" + alias + ".s_low IS NOT NULL)"
	}
	var any []string
	for _, code := range p.Expands {
		any = append(any, b.present(search.Find(p.Type, code), alias))
	}
	if len(any) > 0 {
		return "(" + strings.Join(any, " OR ") + ")"
	}
	return b.exists(p, alias, "true")
}

func (b *builder) patient(c *search.Clause, alias string) string {
	rids := []int64{}
	var others []search.Value // may match something that is not a patient on this server
	for _, v := range c.Values {
		if v.RefType == "Patient" || v.RefType == "" && v.RefID != "" {
			if rid, ok := b.patients[v.RefID]; ok {
				rids = append(rids, rid)
			}
		}
		if v.RefType != "Patient" {
			others = append(others, v)
		}
	}
	switch {
	case len(others) > 0 && b.each:
		return "(" + alias + ".s_patient = ANY(" + b.arg(rids) + ") OR " + b.exists(c.Param, alias, b.references(others)) + ")"
	case len(others) > 0:
		return alias + ".rid IN (SELECT r.rid FROM resource r WHERE r.tenant_id = $1 AND r.res_type = " + b.typeArg(c.Param.Type) + " AND r.s_patient = ANY(" + b.arg(rids) + ")" +
			" UNION ALL SELECT i.rid FROM idx_reference i WHERE i.tenant_id = $1 AND " + b.param(c.Param) + " AND " + b.references(others) + ")"
	case len(rids) == 0:
		return "false"
	case len(rids) == 1:
		return alias + ".s_patient = " + b.arg(rids[0]) // keeps the index order
	}
	return alias + ".s_patient = ANY(" + b.arg(rids) + ")"
}

func (b *builder) tokens(p *search.Param, alias string, values []search.Value) string {
	if p.Promoted != search.CodeColumn && !slices.Contains(p.Expands, "code") {
		return b.exists(p, alias, b.codes(values, "i.code", "i.system"))
	}
	if b.each {
		// COALESCE because "NOT unknown" would leave out a record that has no code.
		sql := "(COALESCE(" + b.codes(values, alias+".s_code", alias+".s_system") + ", false) OR EXISTS (SELECT 1 FROM resource_extra_code x WHERE x.tenant_id = $1 AND x.rid = " +
			alias + ".rid AND " + b.codes(values, "x.code", "x.system") + ")"
		if len(p.Expands) > 0 {
			sql += " OR " + b.exists(p, alias, b.codes(values, "i.code", "i.system"))
		}
		return sql + ")"
	}
	typ := b.typeArg(p.Type)
	sql := alias + ".rid IN (SELECT r.rid FROM resource r WHERE r.tenant_id = $1 AND r.res_type = " + typ + " AND " + b.codes(values, "r.s_code", "r.s_system") +
		" UNION ALL SELECT x.rid FROM resource_extra_code x WHERE x.tenant_id = $1 AND x.res_type = " + typ + " AND " + b.codes(values, "x.code", "x.system")
	if len(p.Expands) > 0 {
		sql += " UNION ALL SELECT i.rid FROM idx_token i WHERE i.tenant_id = $1 AND " + b.param(p) + " AND " + b.codes(values, "i.code", "i.system")
	}
	return sql + ")"
}

// system returns the number of the code system in v. It is false when no resource uses that
// system, so nothing can match. Callers check this before adding the other values of v,
// because PostgreSQL refuses a query with an argument that is never used.
func (b *builder) system(v search.Value) (id int, ok bool) {
	if v.System == nil {
		return 0, true
	}
	id, ok = b.systems[*v.System]
	return id, ok
}

func (b *builder) codes(values []search.Value, code, system string) string {
	var any []string
	var all []string
	useIndex := true
	for _, v := range values {
		id, ok := b.system(v)
		if !ok {
			continue
		}
		var match []string
		if v.Code == "" {
			useIndex = false
		} else {
			all = append(all, v.Code)
			match = append(match, code+" = "+b.arg(v.Code))
		}
		if v.System != nil {
			match = append(match, system+" = "+b.arg(id))
		}
		any = append(any, strings.Join(match, " AND "))
	}
	if len(any) == 0 {
		return "false"
	}
	sql := "(" + strings.Join(any, " OR ") + ")"
	if len(any) > 1 && useIndex {
		sql = code + " = ANY(" + b.arg(all) + ") AND " + sql
	}
	return sql
}

func (b *builder) strings(values []search.Value) string {
	var any []string
	for _, v := range values {
		switch {
		case v.Exact != "":
			any = append(any, "i.norm = "+b.arg(v.Norm)+" AND i.exact = "+b.arg(v.Exact))
		case v.Contains:
			escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(v.Norm)
			any = append(any, "i.norm LIKE "+b.arg("%"+escaped+"%"))
		default:
			// Every text that starts with Norm comes before Norm followed by the last character there is.
			any = append(any, "i.norm >= "+b.arg(v.Norm)+" AND i.norm < "+b.arg(v.Norm+"\U0010FFFF"))
		}
	}
	return "(" + strings.Join(any, " OR ") + ")"
}

func (b *builder) references(values []search.Value) string {
	var any []string
	for _, v := range values {
		switch {
		case v.URL != "":
			url := b.arg(v.URL)
			any = append(any, "i.target_url IS NOT NULL AND md5(i.target_url) = md5("+url+") AND i.target_url = "+url)
		case v.RefType != "":
			any = append(any, "i.target_id = "+b.arg(v.RefID)+" AND i.target_type = "+b.arg(v.RefType))
		default:
			any = append(any, "i.target_id = "+b.arg(v.RefID))
		}
	}
	return "(" + strings.Join(any, " OR ") + ")"
}

// dates compares periods the way FHIR defines it: the period in the resource with the period
// that the search value covers. Some conditions repeat what others imply, to help the index.
func (b *builder) dates(values []search.Value, low, high string) string {
	var any []string
	for _, v := range values {
		// Only what is used may be added to the arguments.
		from := func() string { return b.arg(v.When.Low) }
		to := func() string { return b.arg(v.When.High) }
		inside := func() string { return low + " >= " + from() + " AND " + high + " <= " + to() }
		var sql string
		switch v.Prefix {
		case "ne":
			sql = "NOT (" + inside() + ")"
		case "gt":
			sql = high + " > " + to()
		case "ge":
			sql = high + " >= " + from() + " AND (" + high + " > " + to() + " OR " + low + " >= " + from() + ")"
		case "lt":
			sql = low + " < " + from()
		case "le":
			sql = low + " <= " + to() + " AND (" + low + " < " + from() + " OR " + high + " <= " + to() + ")"
		case "sa":
			after := to()
			sql = low + " > " + after + " AND " + high + " > " + after
		case "eb":
			before := from()
			sql = high + " < " + before + " AND " + low + " < " + before
		case "ap":
			sql = low + " <= " + to() + " AND " + high + " >= " + from()
		default:
			sql = inside() + " AND " + high + " >= " + from() + " AND " + low + " <= " + to()
		}
		any = append(any, "("+sql+")")
	}
	return "(" + strings.Join(any, " OR ") + ")"
}

// near is a quick, slightly too generous version of the comparison in quantities.
func (b *builder) near(v search.Value, low, high string) string {
	number := func(n search.Number, round func(float64) float64) string { return b.arg(round(n.Float())) + "::float8" }
	switch v.Prefix {
	case "ne":
		return low + " IS NOT NULL"
	case "gt", "ge":
		return high + " >= " + number(v.Number, search.Below)
	case "lt", "le":
		return low + " <= " + number(v.Number, search.Above)
	case "sa":
		return low + " >= " + number(v.Number, search.Below)
	case "eb":
		return high + " <= " + number(v.Number, search.Above)
	case "ap":
		return "(" + low + " <= " + number(v.Max, search.Above) + " AND " + high + " >= " + number(v.Min, search.Below) + ")"
	}
	return "(" + low + " >= " + number(v.Min, search.Below) + " AND " + high + " <= " + number(v.Max, search.Above) + ")"
}

func (b *builder) quantities(values []search.Value) string {
	var any []string
	for _, v := range values {
		id, ok := b.system(v)
		if !ok {
			continue
		}
		number := func(n search.Number) string { return b.arg(n.String()) + "::text::numeric" }
		inside := func() string { return "i.exact_low >= " + number(v.Min) + " AND i.exact_high < " + number(v.Max) }
		var sql string
		switch v.Prefix {
		case "ne":
			sql = "NOT (" + inside() + ")"
		case "gt":
			sql = "i.exact_high > " + number(v.Number)
		case "ge":
			sql = "i.exact_high >= " + number(v.Number)
		case "lt":
			sql = "i.exact_low < " + number(v.Number)
		case "le":
			sql = "i.exact_low <= " + number(v.Number)
		case "sa":
			sql = "i.exact_low > " + number(v.Number)
		case "eb":
			sql = "i.exact_high < " + number(v.Number)
		case "ap":
			sql = "i.exact_low <= " + number(v.Max) + " AND i.exact_high >= " + number(v.Min)
		default:
			sql = inside()
		}
		sql += " AND " + b.near(v, "i.low", "i.high")
		if v.Code != "" {
			sql += " AND i.code = " + b.arg(v.Code)
		}
		if v.System != nil {
			sql += " AND i.system = " + b.arg(id)
		}
		any = append(any, "("+sql+")")
	}
	if len(any) == 0 {
		return "false"
	}
	return "(" + strings.Join(any, " OR ") + ")"
}
