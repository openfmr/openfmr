package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/fhir"
)

// Exports in FHIR's bulk format. Starting one saves which versions belong in it, and no records.
// The files are written while they are downloaded. See "Bulk export and import" in
// docs/design/0001-storage-and-tenancy.md.

const (
	// BulkLifetime is how long an export can be downloaded.
	BulkLifetime = 24 * time.Hour
	// maxBulkExports is how many exports one caller can have at a time.
	maxBulkExports = 10
	// bulkRead is the most records to read at once, and bulkSize about how many bytes.
	bulkRead, bulkSize = 500, 4 << 20
)

// BulkFileRecords is the most records in one file. An import accepts as many.
var BulkFileRecords = 10_000

var (
	// ErrTooManyExports means that the caller must delete an export before starting another.
	ErrTooManyExports = errors.New("too many exports")
	// ErrExportChanged means that some records of an export can't be read any more by this caller.
	ErrExportChanged = errors.New("the caller's access changed since the export was started")
)

// BulkRequest says what to export.
type BulkRequest struct {
	Address      string   // that the caller used; the answer repeats it
	Types        []string // only these
	PatientsOnly bool     // only records that belong to a patient
	Since        time.Time
}

// BulkExport is an export that was started.
type BulkExport struct {
	ID      string
	Request string
	AsOf    time.Time // every change up to here is in it
	Expires time.Time
	Files   []BulkFile
}

// BulkFile is one file of an export.
type BulkFile struct {
	Number  int
	Type    string
	Deleted bool // it lists deletions
	Records int

	rids, versions []int64
}

// clock is a time that no change still being saved can be older than. A change gets its time before
// it is visible to others, so with the plain time, the next export since then could miss it.
func (t *Tx) clock(ctx context.Context) (time.Time, error) {
	// Before the question: if the answer is slow, the time must come out too early, never too late.
	asked := now()
	var oldest float64 // seconds that the oldest running transaction of any server has taken
	err := t.tx.QueryRow(ctx, `
		SELECT coalesce(extract(epoch FROM max(clock_timestamp() - xact_start)), 0)::float8 FROM pg_stat_activity
		WHERE datname = current_database() AND usename = current_user`).Scan(&oldest)
	// Several servers can have slightly different clocks. Exporting a record twice does no harm.
	return asked.Add(-time.Duration(oldest*float64(time.Second)) - 5*time.Second).Truncate(time.Millisecond), err
}

// StartBulkExport chooses the versions that belong in an export: those that are current now.
// It also removes exports that nobody can download any more.
func (t *Tx) StartBulkExport(ctx context.Context, c Caller, q BulkRequest) (string, error) {
	// Before the versions are chosen, and in a statement of its own. See clock.
	asOf, err := t.clock(ctx)
	if err != nil {
		return "", err
	}
	// Large tenants need longer than a normal request.
	if _, err := t.tx.Exec(ctx, `SELECT set_config('statement_timeout', '80s', true)`); err != nil {
		return "", err
	}
	if _, err := t.tx.Exec(ctx, `DELETE FROM bulk_export WHERE tenant_id = $1 AND created_at < now() - $2::interval`, t.tenant, BulkLifetime); err != nil {
		return "", err
	}
	var running int
	err = t.tx.QueryRow(ctx, `SELECT count(*) FROM bulk_export WHERE tenant_id = $1 AND issuer = $2 AND subject = $3`,
		t.tenant, c.Issuer, c.Subject).Scan(&running)
	if err != nil {
		return "", err
	}
	if running >= maxBulkExports {
		return "", ErrTooManyExports
	}
	id := rand.Text()
	_, err = t.tx.Exec(ctx, `INSERT INTO bulk_export (tenant_id, export_id, issuer, subject, request, as_of) VALUES ($1, $2, $3, $4, $5, $6)`,
		t.tenant, id, c.Issuer, c.Subject, q.Address, asOf)
	if err != nil {
		return "", err
	}

	args := []any{t.tenant, id, q.Types, BulkFileRecords}
	arg := adder(&args)
	where := ""
	if q.Since.IsZero() {
		where += " AND NOT r.deleted"
	} else {
		where += " AND r.last_updated >= " + arg(q.Since)
	}
	// The patients of a deleted record are only known from its last version.
	version := "EXISTS (SELECT 1 FROM resource_version v WHERE v.tenant_id = $1 AND v.rid = r.rid AND v.version_id = r.version_id AND "
	if q.PatientsOnly {
		where += " AND " + version + "cardinality(v.patients) > 0)"
	}
	if !t.access.all {
		where += " AND (r.res_type = ANY(" + arg(shared) + ") OR " + version + t.access.ownsVersion("v", arg) + "))"
	}
	// Patients come first, because an import needs them before the records that refer to them.
	_, err = t.tx.Exec(ctx, `
		INSERT INTO bulk_export_file (tenant_id, export_id, number, res_type, deleted, rids, versions)
		SELECT $1, $2, row_number() OVER (ORDER BY deleted, res_type <> 'Patient', res_type, part), res_type, deleted,
			array_agg(rid ORDER BY rid), array_agg(version_id ORDER BY rid)
		FROM (
			SELECT r.res_type, r.deleted, r.rid, r.version_id,
				(row_number() OVER (PARTITION BY r.deleted, r.res_type ORDER BY r.rid) - 1) / $4::int AS part
			FROM resource r WHERE r.tenant_id = $1 AND r.res_type = ANY($3)`+where+`
		) x GROUP BY res_type, deleted, part`, args...)
	return id, err
}

// BulkExport returns an export that this caller started, without what is in its files.
func (t *Tx) BulkExport(ctx context.Context, c Caller, id string) (BulkExport, error) {
	x := BulkExport{ID: id}
	var created time.Time
	err := t.tx.QueryRow(ctx, `SELECT request, as_of, created_at FROM bulk_export
		WHERE tenant_id = $1 AND export_id = $2 AND issuer = $3 AND subject = $4 AND created_at > now() - $5::interval`,
		t.tenant, id, c.Issuer, c.Subject, BulkLifetime).Scan(&x.Request, &x.AsOf, &created)
	if errors.Is(err, pgx.ErrNoRows) {
		return x, ErrNotFound
	} else if err != nil {
		return x, err
	}
	x.Expires = created.Add(BulkLifetime)
	rows, err := t.tx.Query(ctx, `SELECT number, res_type, deleted, cardinality(rids) FROM bulk_export_file
		WHERE tenant_id = $1 AND export_id = $2 ORDER BY number`, t.tenant, id)
	if err != nil {
		return x, err
	}
	var f BulkFile
	_, err = pgx.ForEachRow(rows, []any{&f.Number, &f.Type, &f.Deleted, &f.Records}, func() error { x.Files = append(x.Files, f); return nil })
	return x, err
}

// DeleteBulkExport forgets an export that this caller started.
func (t *Tx) DeleteBulkExport(ctx context.Context, c Caller, id string) error {
	if _, err := t.BulkExport(ctx, c, id); err != nil {
		return err
	}
	_, err := t.tx.Exec(ctx, `DELETE FROM bulk_export WHERE tenant_id = $1 AND export_id = $2`, t.tenant, id)
	return err
}

// visible returns a condition on rows v of resource_version, or nothing if there is no limit.
func (f *BulkFile) visible(t *Tx, arg func(any) string) string {
	if !t.access.limited(f.Type) {
		return ""
	}
	return " AND " + t.access.ownsVersion("v", arg)
}

// OpenBulkFile finds a file of an export and the ids of all patients it is about. It fails with
// [ErrExportChanged] unless the caller may still see every record in it.
func (t *Tx) OpenBulkFile(ctx context.Context, c Caller, id string, number int) (f BulkFile, patients []string, err error) {
	if _, err := t.BulkExport(ctx, c, id); err != nil {
		return f, nil, err
	}
	f.Number = number
	err = t.tx.QueryRow(ctx, `SELECT res_type, deleted, rids, versions FROM bulk_export_file WHERE tenant_id = $1 AND export_id = $2 AND number = $3`,
		t.tenant, id, number).Scan(&f.Type, &f.Deleted, &f.rids, &f.versions)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, nil, ErrNotFound
	} else if err != nil {
		return f, nil, err
	}
	f.Records = len(f.rids)
	args := []any{t.tenant, f.rids, f.versions}
	var readable int
	err = t.tx.QueryRow(ctx, `
		WITH v AS MATERIALIZED (
			SELECT v.patients FROM unnest($2::bigint[], $3::bigint[]) f(rid, version_id)
			JOIN resource_version v ON v.tenant_id = $1 AND v.rid = f.rid AND v.version_id = f.version_id`+f.visible(t, adder(&args))+`
		)
		SELECT (SELECT count(*) FROM v), ARRAY(
			SELECT r.id FROM resource r WHERE r.tenant_id = $1 AND r.rid IN (SELECT unnest(v.patients) FROM v) ORDER BY r.id)`, args...).
		Scan(&readable, &patients)
	if err == nil && readable != f.Records {
		err = ErrExportChanged
	}
	return f, patients, err
}

// ReadBulkFile returns some records of a file, starting after the first skip, in the file's order.
// It checks again that the caller may see them.
func (t *Tx) ReadBulkFile(ctx context.Context, f BulkFile, skip int) ([]Record, error) {
	end := min(skip+bulkRead, len(f.rids))
	args := []any{t.tenant, f.rids[skip:end], f.versions[skip:end]}
	codecs, err := t.codecsFor(ctx, args) // now, because the connection is busy while rows are read
	if err != nil {
		return nil, err
	}
	rows, err := t.tx.Query(ctx, `
		SELECT f.n, r.id, v.version_id, v.last_updated, v.method, v.content, v.dict_id
		FROM unnest($2::bigint[], $3::bigint[]) WITH ORDINALITY f(rid, version_id, n)
		JOIN resource_version v ON v.tenant_id = $1 AND v.rid = f.rid AND v.version_id = f.version_id
		JOIN resource r ON r.tenant_id = $1 AND r.rid = f.rid
		WHERE true`+f.visible(t, adder(&args))+` ORDER BY f.n`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Record
	for size := 0; size < bulkSize && rows.Next(); {
		r := Record{Type: f.Type}
		var n int
		var dict *int
		if err := rows.Scan(&n, &r.ID, &r.Version, &r.LastUpdated, &r.Method, &r.Content, &dict); err != nil {
			return nil, err
		}
		if n != len(list)+1 { // one is missing
			return nil, ErrExportChanged
		}
		if dict != nil {
			if r.Content, err = codecs[*dict].decompress(r.Content); err != nil {
				return nil, fmt.Errorf("%s version %d: %w", r.Type, r.Version, err)
			}
		}
		size += len(r.Content)
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, ErrExportChanged
	}
	return list, nil
}

// codecsFor returns the codecs of the versions in args: the tenant, row numbers and version numbers.
func (t *Tx) codecsFor(ctx context.Context, args []any) (map[int]*codec, error) {
	rows, err := t.tx.Query(ctx, `
		SELECT DISTINCT v.dict_id FROM unnest($2::bigint[], $3::bigint[]) f(rid, version_id)
		JOIN resource_version v ON v.tenant_id = $1 AND v.rid = f.rid AND v.version_id = f.version_id WHERE v.dict_id IS NOT NULL`, args...)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, err
	}
	found := map[int]*codec{}
	for _, id := range ids {
		if found[id], err = t.codecs.get(ctx, t.tx, id); err != nil {
			return nil, err
		}
	}
	return found, nil
}

// Same reports whether a record has the content of o, apart from its version number and time.
func (r Record) Same(o fhir.Object) bool {
	saved, err := fhir.Parse(r.Content)
	return err == nil && reflect.DeepEqual(withoutVersion(saved), withoutVersion(o))
}

func withoutVersion(o fhir.Object) fhir.Object {
	o = maps.Clone(o)
	if meta, ok := o["meta"].(fhir.Object); ok {
		meta = maps.Clone(meta)
		delete(meta, "versionId")
		delete(meta, "lastUpdated")
		if o["meta"] = meta; len(meta) == 0 {
			delete(o, "meta")
		}
	}
	return o
}
