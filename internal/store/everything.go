package store

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/search"
)

// Reading many records at once that no search describes: all versions of one type, and all records
// of one patient.

var errCursor = &search.Error{Param: "_cursor", Message: "is not valid; use the links in the previous answer"}

// TypeHistory returns versions of all records of a type, newest first, and the cursor of the next
// page if there is one. A zero since and an empty cursor mean from the start. A limited caller gets
// the same versions as from the [Tx.History] of each record.
func (t *Tx) TypeHistory(ctx context.Context, resourceType string, since time.Time, cursor string, count int) (list []Record, next string, err error) {
	var last *Record
	var rid int64
	if cursor != "" {
		if last, rid, err = t.position(ctx, resourceType, cursor); err != nil {
			return nil, "", err
		}
	}
	sql, args := t.typeHistorySQL(resourceType, since, last, rid, count+1)
	rows, err := t.tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, "", err
	}
	if list, err = t.unpack(ctx, rows, resourceType); err != nil {
		return nil, "", err
	}
	if len(list) > count {
		list = list[:count]
		last := list[count-1]
		next = base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%d %d %s", last.LastUpdated.UnixMicro(), last.Version, last.ID))
	}
	return list, next, nil
}

// typeHistorySQL finds the versions after last, which belongs to the row rid.
func (t *Tx) typeHistorySQL(resourceType string, since time.Time, last *Record, rid int64, limit int) (sql string, args []any) {
	args = []any{t.tenant, resourceType, limit}
	arg := adder(&args)
	where := t.versionLimits(resourceType, since, arg) + t.access.current(resourceType, arg)
	if last != nil {
		at := arg(last.LastUpdated)
		where += " AND v.last_updated <= " + at + " AND (v.last_updated, v.rid, v.version_id) < (" + at + ", " + arg(rid) + ", " + arg(last.Version) + ")"
	}
	return `
		SELECT r.id, v.version_id, v.last_updated, v.method, v.content, v.dict_id
		FROM resource_version v JOIN resource r ON r.tenant_id = $1 AND r.rid = v.rid
		WHERE v.tenant_id = $1 AND v.res_type = $2` + where + `
		ORDER BY v.last_updated DESC, v.rid DESC, v.version_id DESC LIMIT $3`, args
}

// position reads a cursor of TypeHistory. The row number only puts versions with exactly the same
// time in order. It is 0 for a version that the caller may not see, as for one that does not exist.
func (t *Tx) position(ctx context.Context, resourceType, cursor string) (last *Record, rid int64, err error) {
	last = &Record{}
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	var micros int64
	if err == nil {
		_, err = fmt.Sscanf(string(b), "%d %d %s", &micros, &last.Version, &last.ID)
	}
	const year9999 = 253402300799999999 // PostgreSQL and Go both know these times
	if err != nil || micros < 0 || micros > year9999 || strings.ContainsRune(last.ID, 0) {
		return last, 0, errCursor
	}
	last.LastUpdated = time.UnixMicro(micros).UTC()
	args := []any{t.tenant, resourceType, last.ID, last.Version, last.LastUpdated}
	arg := adder(&args)
	err = t.tx.QueryRow(ctx, `
		SELECT v.rid FROM resource r JOIN resource_version v ON v.tenant_id = $1 AND v.rid = r.rid
		WHERE r.tenant_id = $1 AND r.res_type = $2 AND r.id = $3 AND v.version_id = $4 AND v.last_updated = $5`+
		t.versionLimits(resourceType, time.Time{}, arg)+t.access.current(resourceType, arg), args...).Scan(&rid)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return last, rid, err
}

// EverythingQuery asks for the records of one patient.
type EverythingQuery struct {
	Patient    string
	Types      []string  // only these types that belong to patients
	Linked     []string  // and of the records they refer to, only these
	Since      time.Time // only what changed since then
	Start, End time.Time // only records about this time, and those without a date
	Count      int
	Cursor     string
}

// Everything returns a page of the records that belong to a patient, starting with the patient, and
// the records that those on the page refer to.
func (t *Tx) Everything(ctx context.Context, q EverythingQuery) (res *Result, next string, err error) {
	patient, err := t.Read(ctx, "Patient", q.Patient)
	if err != nil {
		return nil, "", err
	}
	rid, _, err := t.find(ctx, "Patient", q.Patient)
	if err != nil {
		return nil, "", err
	}
	res = &Result{}
	rids := []int64{}
	wantsPatient := false
	var types []string
	for _, typ := range q.Types {
		if typ == "Patient" {
			wantsPatient = !patient.LastUpdated.Before(q.Since)
		} else { // a link to another patient does not make them part of this one's record
			types = append(types, typ)
		}
	}
	after := int64(0)
	if q.Cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		typ, id, ok := strings.Cut(string(b), "/")
		if err != nil || !ok || strings.ContainsRune(string(b), 0) {
			return nil, "", errCursor
		}
		if typ != "Patient" {
			if after, _, err = t.find(ctx, typ, id); errors.Is(err, ErrNotFound) {
				return nil, "", errCursor
			} else if err != nil {
				return nil, "", err
			}
		}
	} else if wantsPatient {
		res.Matches = append(res.Matches, Found{"Patient", q.Patient, patient.Content})
		rids = append(rids, rid)
	}

	add := func(sql string, args []any, each func(rid int64, f Found)) error {
		rows, err := t.tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		var rid int64
		var f Found
		_, err = pgx.ForEachRow(rows, []any{&rid, &f.Type, &f.ID, &f.Content}, func() error {
			each(rid, f)
			f = Found{}
			return nil
		})
		return err
	}
	// In the order in which they were first saved, so that new records can't upset the pages.
	sql, args := t.everythingSQL(q, types, rid, after, q.Count-len(rids)+1)
	err = add(sql, args, func(rid int64, f Found) {
		if len(res.Matches) == q.Count {
			last := res.Matches[q.Count-1]
			next = base64.RawURLEncoding.EncodeToString([]byte(last.Type + "/" + last.ID))
			return
		}
		res.Matches, rids = append(res.Matches, f), append(rids, rid)
	})
	if err != nil || len(rids) == 0 || len(q.Linked) == 0 {
		return res, next, err
	}

	sql, args = t.linkedSQL(q.Linked, rids)
	err = add(sql, args, func(_ int64, f Found) { res.Included = append(res.Included, f) })
	if err == nil && len(res.Included) > maxIncluded {
		err = ErrTooManyIncluded
	}
	return res, next, err
}

const foundColumns = `SELECT t.rid, t.res_type, t.id, convert_to(t.content::text, 'UTF8') FROM `

// everythingSQL finds the records of the patient in row rid that come after the row after.
func (t *Tx) everythingSQL(q EverythingQuery, types []string, rid, after int64, limit int) (sql string, args []any) {
	args = []any{t.tenant, rid, after, types, limit}
	arg := adder(&args)
	where := ""
	if !q.Since.IsZero() {
		where += " AND t.last_updated >= " + arg(q.Since)
	}
	if !q.Start.IsZero() {
		where += " AND (t.s_end IS NULL OR t.s_end >= " + arg(q.Start) + ")"
	}
	if !q.End.IsZero() {
		where += " AND (t.s_start IS NULL OR t.s_start <= " + arg(q.End) + ")"
	}
	if !t.access.all { // none of the shared types belongs to a patient
		where += " AND " + t.access.owns("t.rid", arg)
	}
	return foundColumns + `resource_compartment c JOIN resource t ON t.tenant_id = $1 AND t.rid = c.rid
		WHERE c.tenant_id = $1 AND c.patient_rid = $2 AND c.rid > $3 AND NOT t.deleted AND t.res_type = ANY($4)` + where + `
		ORDER BY c.rid LIMIT $5`, args
}

// linkedSQL finds the records of some types that the rows rids refer to.
func (t *Tx) linkedSQL(types []string, rids []int64) (sql string, args []any) {
	args = []any{t.tenant, rids, types, maxIncluded + 1}
	return foundColumns + `resource t WHERE t.tenant_id = $1 AND NOT t.deleted AND t.res_type = ANY($3) AND t.rid IN (
			SELECT r.rid FROM idx_reference l JOIN resource r ON r.tenant_id = $1 AND r.res_type = l.target_type AND r.id = l.target_id
			WHERE l.tenant_id = $1 AND l.rid = ANY($2))` + t.includeAccess(types, &args) + `
		ORDER BY t.res_type, t.rid LIMIT $4`, args
}
