package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/search"
)

// MaxLinked is the most linked records that are looked up before a search. Only tests change it.
//
// PostgreSQL can't guess well how many patients are called Rai, and a wrong guess can make it read
// a whole table. So the linked records are found first. Knowing exactly which they are, it can
// choose the right index. When there are more than this, the links of each record are checked
// as the results are read.
var MaxLinked = 1000

// matches are the records that a condition on linked records allows.
type matches struct {
	many bool     // too many to list
	rids []int64  // the linked records, or those they refer to when the link leads back
	ids  []string // the ids of the linked records
}

// resolve looks up the linked records for a condition.
func (b *builder) resolve(ctx context.Context, c *search.Clause) error {
	if c.Link == nil {
		return nil
	}
	for i := range c.Link.To {
		to := &c.Link.To[i]
		if err := b.resolve(ctx, &to.Clause); err != nil { // the far end first
			return err
		}
		m, err := b.find(ctx, c, to)
		if err != nil {
			return err
		}
		b.linked[c] = append(b.linked[c], m)
	}
	return nil
}

func (b *builder) find(ctx context.Context, c *search.Clause, to *search.Linked) (m matches, err error) {
	sql, args := b.findSQL(to)
	if sql == "" {
		return m, nil
	}
	rows, err := b.tx.tx.Query(ctx, sql, args...)
	if err != nil {
		return m, err
	}
	var rid int64
	var id string
	var patient *int64
	var patients []int64
	seen := map[int64]bool{}
	_, err = pgx.ForEachRow(rows, []any{&rid, &id, &patient}, func() error {
		m.rids, m.ids = append(m.rids, rid), append(m.ids, id)
		if patient != nil && !seen[*patient] {
			seen[*patient] = true
			patients = append(patients, *patient)
		}
		return nil
	})
	switch {
	case err != nil:
		return m, err
	case len(m.rids) > MaxLinked:
		return matches{many: true}, nil
	case !c.Link.Back:
		return m, nil
	case inPatientColumn(c, c.Link.From):
		return matches{rids: patients}, nil
	}
	rows, err = b.tx.tx.Query(ctx, `SELECT DISTINCT r.rid FROM idx_reference i JOIN resource r ON r.tenant_id = $1 AND r.res_type = $2 AND r.id = i.target_id
		WHERE i.tenant_id = $1 AND i.rid = ANY($3) AND i.param_id = $4 AND i.target_type = $2`,
		b.tx.tenant, c.Link.From, m.rids, b.tx.params.id(c.Param.Type, c.Param.Code))
	if err != nil {
		return m, err
	}
	rids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	return matches{rids: rids}, err
}

// findSQL finds up to one more linked record than MaxLinked. The SQL is empty when nothing can match.
func (b *builder) findSQL(to *search.Linked) (sql string, args []any) {
	sub := *b
	sub.typ, sub.args = to.Type, []any{b.tx.tenant, to.Type}
	limit := MaxLinked + 1
	set := sub.linkedRows(to, limit)
	if set == "" {
		return "", nil
	}
	return "SELECT * FROM (" + set + ") m LIMIT " + sub.arg(limit), sub.args
}

// inPatientColumn reports whether a link to a type is kept in s_patient, and not in idx_reference.
func inPatientColumn(c *search.Clause, target string) bool {
	return c.Param.Promoted == search.PatientColumn && target == "Patient"
}

// linkedRows returns SQL for the linked records that match, up to a limit: the row number, id and patient.
// The same record may appear twice. The SQL is empty when nothing can match.
func (b *builder) linkedRows(to *search.Linked, limit int) string {
	var branches []string
	add := func(alias, table, id, where string) {
		branches = append(branches, "(SELECT "+alias+".rid, "+id+", "+alias+".s_patient FROM "+table+" "+alias+" WHERE "+alias+".tenant_id = $1 AND "+
			alias+".res_type = $2"+where+b.access(to.Type, alias)+" LIMIT "+b.arg(limit)+")")
	}
	if !leads(&to.Clause) {
		add("r", "resource", "r.id", " AND NOT r.deleted AND "+b.clause(&to.Clause, "r"))
	} else {
		for _, v := range to.Clause.Values {
			if main, extra, ok := b.lead(v, "r", "x"); ok {
				add("r", "resource", "r.id", main)
				add("x", "resource_extra_code", "(SELECT id FROM resource r WHERE r.tenant_id = $1 AND r.rid = x.rid)", extra)
			}
		}
	}
	return strings.Join(branches, " UNION ALL ")
}

// link returns a condition on linked records.
func (b *builder) link(c *search.Clause, alias string) string {
	var any []string
	for i, m := range b.linked[c] {
		to := &c.Link.To[i]
		if m.many {
			any = append(any, b.linkEach(c, to, alias))
		} else if len(m.rids) > 0 {
			any = append(any, b.linkList(c, to, m, alias))
		}
	}
	if len(any) == 0 {
		return "false"
	}
	return "(" + strings.Join(any, " OR ") + ")"
}

// linkList is for linked records that are known.
func (b *builder) linkList(c *search.Clause, to *search.Linked, m matches, alias string) string {
	column := alias + ".rid"
	if !c.Link.Back {
		if !inPatientColumn(c, to.Type) {
			return b.exists(c.Param, alias, "i.target_id = ANY("+b.arg(m.ids)+") AND i.target_type = "+b.typeArg(to.Type))
		}
		column = alias + ".s_patient"
	}
	if len(m.rids) == 1 {
		return column + " = " + b.arg(m.rids[0]) // keeps the index order
	}
	return column + " = ANY(" + b.arg(m.rids) + ")"
}

// linkEach checks the links of one record at a time. This suits a condition that many records meet.
//
// OFFSET 0 stops PostgreSQL from turning the parts into one large join. It would have to guess
// the best order for that, and a wrong guess can take minutes even with little data.
func (b *builder) linkEach(c *search.Clause, to *search.Linked, alias string) string {
	defer func(each bool) { b.each = each }(b.each)
	b.each = true
	b.links++
	l := fmt.Sprintf("l%d", b.links) // the linked record
	exists := func(from, where string) string {
		return "EXISTS (SELECT 1 FROM " + from + " WHERE " + where + " OFFSET 0)"
	}
	// This is a function because the arguments must only be added when they are used.
	matches := func() string {
		return " AND NOT " + l + ".deleted AND " + b.clause(&to.Clause, l) + b.access(to.Type, l)
	}

	if !c.Link.Back {
		if inPatientColumn(c, to.Type) {
			return exists("resource "+l, l+".tenant_id = $1 AND "+l+".rid = "+alias+".s_patient"+matches())
		}
		typ := b.typeArg(to.Type)
		return exists("idx_reference i JOIN resource "+l+" ON "+l+".tenant_id = $1 AND "+l+".res_type = "+typ+" AND "+l+".id = i.target_id",
			"i.tenant_id = $1 AND i.rid = "+alias+".rid AND "+b.param(c.Param)+" AND i.target_type = "+typ+matches())
	}
	if !inPatientColumn(c, c.Link.From) {
		return exists("resource t JOIN idx_reference i ON i.tenant_id = $1 AND "+b.param(c.Param)+" AND i.target_id = t.id AND i.target_type = t.res_type"+
			" JOIN resource "+l+" ON "+l+".tenant_id = $1 AND "+l+".rid = i.rid",
			"t.tenant_id = $1 AND t.rid = "+alias+".rid"+matches())
	}
	about := func(alias2 string) string {
		return alias2 + ".tenant_id = $1 AND " + alias2 + ".res_type = " + b.typeArg(to.Type) + " AND " + alias2 + ".s_patient = " + alias + ".rid"
	}
	if !leads(&to.Clause) {
		return exists("resource "+l, about(l)+matches())
	}
	var any []string // the indexes hold the patient and the code together
	for _, v := range to.Clause.Values {
		if main, extra, ok := b.lead(v, l, l+"x"); ok {
			any = append(any, exists("resource "+l, about(l)+main+b.access(to.Type, l)),
				exists("resource_extra_code "+l+"x", about(l+"x")+extra+b.access(to.Type, l+"x")))
		}
	}
	if len(any) == 0 {
		return "false"
	}
	return "(" + strings.Join(any, " OR ") + ")"
}
