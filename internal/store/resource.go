package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
)

var (
	// ErrDeleted means the resource existed and was deleted.
	ErrDeleted = errors.New("deleted")
	// ErrVersionConflict means someone else changed the resource first.
	ErrVersionConflict = errors.New("version conflict")
	// ErrMissingReference means the resource points to a patient that does not exist.
	ErrMissingReference = errors.New("reference to a patient that does not exist")
)

// Record is one version of a resource.
type Record struct {
	Type        string
	ID          string
	Version     int64
	LastUpdated time.Time
	Method      string // the HTTP method that made this version
	Content     []byte // JSON; nil when this version is a deletion
}

// Deleted reports whether this version is a deletion.
func (r Record) Deleted() bool { return r.Content == nil }

// Document is a resource that has been checked and is ready to save.
type Document struct {
	Object   fhir.Object
	Patients []string // ids of the local patients it refers to; they must exist
	Values   *search.Values
	Patch    bool // it was made by changing parts of the saved one

	// For search parameters from packages, as in [search.Extract].
	Base string
	Zone *time.Location
}

// LockCondition makes other transactions that lock the same conditions wait until this one ends.
func (t *Tx) LockCondition(ctx context.Context, key string) error {
	_, err := t.tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, $2))`, key, t.tenant)
	return err
}

// Create saves a new resource. The id must come from [NewID], or be empty to choose one here.
// It adds the id and version to d.Object.
func (t *Tx) Create(ctx context.Context, resourceType, id string, d Document) (Record, error) {
	if id == "" {
		id = NewID()
	}
	r := Record{Type: resourceType, ID: id, Version: 1, LastUpdated: now(), Method: "POST"}
	if err := t.mayWrite(resourceType); err != nil {
		return r, err
	}
	var teams []int
	if resourceType == "Patient" && !t.access.all {
		if teams = t.access.mayRegister(); len(teams) == 0 {
			return r, ErrNotAllowed // a new patient is nobody the caller may reach
		}
	}
	created, err := t.insert(ctx, &r, d)
	if err == nil && !created {
		err = errors.New("store: new id is already in use")
	}
	if err == nil && len(teams) > 0 {
		err = t.joinTeams(ctx, id, teams)
	}
	return r, err
}

// Update saves a new version of a resource, or creates it if the id is unused.
// With ifMatch, it only succeeds when that is still the current version.
//
// A caller who is limited to some patients can't choose the id of a new record. Otherwise the
// answer would show which ids are in use by records that they can't see.
func (t *Tx) Update(ctx context.Context, resourceType, id string, d Document, ifMatch *int64) (r Record, created bool, err error) {
	r = Record{Type: resourceType, ID: id, Method: "PUT"}
	if d.Patch {
		r.Method = "PATCH"
	}
	if err := t.mayWrite(resourceType); err != nil {
		return r, false, err
	}
	for range 3 {
		h, err := t.lock(ctx, resourceType, id)
		if errors.Is(err, ErrNotFound) && t.access.all {
			if ifMatch != nil {
				return r, false, ErrVersionConflict
			}
			r.Version, r.LastUpdated = 1, now()
			created, err := t.insert(ctx, &r, d)
			if err != nil || created {
				return r, created, err
			}
			continue // another request created it first, so update that one
		} else if err != nil {
			return r, false, err
		}
		if ifMatch != nil && *ifMatch != h.version {
			return r, false, ErrVersionConflict
		}
		r.Version, r.LastUpdated = h.next()
		if err := prepare(&r, d.Object); err != nil {
			return r, false, err
		}
		x, err := t.prepareIndex(ctx, r, d)
		if err != nil {
			return r, false, err
		}
		patients := x.compartment(resourceType, h.rid)
		if err := t.maySave(patients); err != nil {
			return r, false, err
		}
		_, err = t.tx.Exec(ctx, `
			UPDATE resource SET version_id = $11, last_updated = $12, deleted = false, content = $13, `+setColumns+`
			WHERE tenant_id = $1 AND rid = $2`,
			append(append([]any{t.tenant, h.rid}, x.args()...), r.Version, r.LastUpdated, r.Content)...)
		if err != nil {
			return r, false, err
		}
		if err := t.clearIndex(ctx, h.rid); err != nil {
			return r, false, err
		}
		if err := t.saveIndex(ctx, h.rid, resourceType, x, r.LastUpdated, false); err != nil {
			return r, false, err
		}
		return r, h.deleted, t.addVersion(ctx, h.rid, r, patients)
	}
	return r, false, ErrVersionConflict
}

// Delete marks a resource as deleted. Its history stays.
// Deleting it again changes nothing and returns the existing deletion.
func (t *Tx) Delete(ctx context.Context, resourceType, id string, ifMatch *int64) (Record, error) {
	r := Record{Type: resourceType, ID: id, Method: "DELETE"}
	if err := t.mayWrite(resourceType); err != nil {
		return r, err
	}
	h, err := t.lock(ctx, resourceType, id)
	if err != nil {
		return r, err
	}
	if ifMatch != nil && *ifMatch != h.version {
		return r, ErrVersionConflict
	}
	if h.deleted {
		r.Version, r.LastUpdated = h.version, h.lastUpdated
		return r, nil
	}
	r.Version, r.LastUpdated = h.next()
	var patients []int64
	err = t.tx.QueryRow(ctx, `SELECT ARRAY(SELECT patient_rid FROM resource_compartment WHERE tenant_id = $1 AND rid = $2)`,
		t.tenant, h.rid).Scan(&patients)
	if err != nil {
		return r, err
	}
	_, err = t.tx.Exec(ctx, `
		UPDATE resource SET version_id = $11, last_updated = $12, deleted = true, content = NULL, `+setColumns+`
		WHERE tenant_id = $1 AND rid = $2`,
		append(append([]any{t.tenant, h.rid}, columns{}.args()...), r.Version, r.LastUpdated)...)
	if err != nil {
		return r, err
	}
	if err := t.clearIndex(ctx, h.rid); err != nil {
		return r, err
	}
	if hasLinks(resourceType) {
		batch := &pgx.Batch{}
		t.queueUnlink(batch, h.rid)
		if err := t.tx.SendBatch(ctx, batch).Close(); err != nil {
			return r, err
		}
	}
	return r, t.addVersion(ctx, h.rid, r, patients)
}

// Read returns the current version. A deleted resource returns [ErrDeleted] and its last version number.
func (t *Tx) Read(ctx context.Context, resourceType, id string) (Record, error) {
	r := Record{Type: resourceType, ID: id}
	args := []any{t.tenant, resourceType, id}
	err := t.tx.QueryRow(ctx, `
		SELECT r.version_id, r.last_updated, r.content::text FROM resource r
		WHERE r.tenant_id = $1 AND r.res_type = $2 AND r.id = $3`+t.access.current(resourceType, adder(&args)), args...).
		Scan(&r.Version, &r.LastUpdated, &r.Content)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, t.missing(ctx, resourceType, id)
	}
	if err == nil && r.Deleted() {
		return r, ErrDeleted
	}
	return r, err
}

// ReadVersion returns one version exactly as it was saved.
func (t *Tx) ReadVersion(ctx context.Context, resourceType, id string, version int64) (Record, error) {
	rid, _, err := t.find(ctx, resourceType, id)
	if err != nil {
		return Record{}, err
	}
	list, err := t.versions(ctx, rid, resourceType, id, time.Time{}, version+1, 1)
	if err != nil {
		return Record{}, err
	}
	if len(list) == 0 || list[0].Version != version {
		return Record{}, ErrNotFound
	}
	if list[0].Deleted() {
		return list[0], ErrDeleted
	}
	return list[0], nil
}

// History returns up to limit versions, newest first, and the total number of versions.
// With before above 0, it returns only versions older than that one, and with since, only those
// saved since then.
//
// A record can move from one patient to another. A caller who is limited to some patients must be
// able to see the current version, and then gets only the versions that belonged to those patients.
func (t *Tx) History(ctx context.Context, resourceType, id string, since time.Time, before int64, limit int) (list []Record, total int, err error) {
	rid, newest, err := t.find(ctx, resourceType, id)
	if err != nil {
		return nil, 0, err
	}
	total = int(newest) // versions are numbered 1, 2, 3 with no gaps
	if t.access.limited(resourceType) || !since.IsZero() {
		args := []any{t.tenant, rid}
		err := t.tx.QueryRow(ctx, `SELECT count(*) FROM resource_version v WHERE v.tenant_id = $1 AND v.rid = $2`+
			t.versionLimits(resourceType, since, adder(&args)), args...).Scan(&total)
		if err != nil {
			return nil, 0, err
		}
	}
	list, err = t.versions(ctx, rid, resourceType, id, since, before, limit)
	return list, total, err
}

// versionLimits returns the conditions on rows v of resource_version for a caller and a time.
func (t *Tx) versionLimits(resourceType string, since time.Time, arg func(any) string) (sql string) {
	if t.access.limited(resourceType) {
		sql = " AND " + t.access.ownsVersion("v", arg)
	}
	if !since.IsZero() {
		sql += " AND v.last_updated >= " + arg(since)
	}
	return sql
}

func (t *Tx) versions(ctx context.Context, rid int64, resourceType, id string, since time.Time, before int64, limit int) ([]Record, error) {
	args := []any{t.tenant, rid, before, limit, id}
	rows, err := t.tx.Query(ctx, `
		SELECT $5::text, v.version_id, v.last_updated, v.method, v.content, v.dict_id FROM resource_version v
		WHERE v.tenant_id = $1 AND v.rid = $2 AND ($3::bigint <= 0 OR v.version_id < $3)`+t.versionLimits(resourceType, since, adder(&args))+`
		ORDER BY v.version_id DESC LIMIT $4`, args...)
	if err != nil {
		return nil, err
	}
	return t.unpack(ctx, rows, resourceType)
}

// unpack reads rows with the id, version, time, method, compressed content and dictionary of versions.
func (t *Tx) unpack(ctx context.Context, rows pgx.Rows, resourceType string) ([]Record, error) {
	var list []Record
	var dicts []*int
	r := Record{Type: resourceType}
	var dict *int
	_, err := pgx.ForEachRow(rows, []any{&r.ID, &r.Version, &r.LastUpdated, &r.Method, &r.Content, &dict}, func() error {
		list, dicts = append(list, r), append(dicts, dict)
		r.Content, dict = nil, nil
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := range list {
		if dicts[i] == nil {
			continue
		}
		c, err := t.codecs.get(ctx, t.tx, *dicts[i])
		if err != nil {
			return nil, err
		}
		if list[i].Content, err = c.decompress(list[i].Content); err != nil {
			return nil, fmt.Errorf("version %d: %w", list[i].Version, err)
		}
	}
	return list, nil
}

// head is the current state of a resource whose row is locked until the transaction ends.
type head struct {
	rid         int64
	version     int64
	lastUpdated time.Time
	deleted     bool
}

// next returns the following version number, and a time that is never earlier than the last one.
func (h head) next() (int64, time.Time) {
	at := now()
	if at.Before(h.lastUpdated) {
		at = h.lastUpdated.UTC()
	}
	return h.version + 1, at
}

// lock makes other changes to the same resource wait, so each gets its own version number.
func (t *Tx) lock(ctx context.Context, resourceType, id string) (h head, err error) {
	limited := t.access.limited(resourceType)
	if limited { // before waiting for a lock, which would show that a hidden record exists
		if _, _, err := t.find(ctx, resourceType, id); err != nil {
			return h, err
		}
	}
	err = t.tx.QueryRow(ctx, `
		SELECT rid, version_id, last_updated, deleted FROM resource
		WHERE tenant_id = $1 AND res_type = $2 AND id = $3 FOR UPDATE`, t.tenant, resourceType, id).
		Scan(&h.rid, &h.version, &h.lastUpdated, &h.deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	if err == nil && limited { // it may have moved to another patient while this waited
		_, _, err = t.find(ctx, resourceType, id)
	}
	return h, err
}

func (t *Tx) insert(ctx context.Context, r *Record, d Document) (created bool, err error) {
	if err := prepare(r, d.Object); err != nil {
		return false, err
	}
	x, err := t.prepareIndex(ctx, *r, d)
	if err != nil {
		return false, err
	}
	if err := t.maySave(x.compartment(r.Type, 0)); err != nil {
		return false, err
	}
	var rid int64
	err = t.tx.QueryRow(ctx, `
		INSERT INTO resource (tenant_id, res_type, s_patient, s_system, s_code, s_start, s_end, s_wide, s_low, s_high,
			id, version_id, last_updated, content)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14) ON CONFLICT DO NOTHING RETURNING rid`,
		append(append([]any{t.tenant, r.Type}, x.args()...), r.ID, r.Version, r.LastUpdated, r.Content)...).Scan(&rid)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if err := t.saveIndex(ctx, rid, r.Type, x, r.LastUpdated, true); err != nil {
		return false, err
	}
	return true, t.addVersion(ctx, rid, *r, x.compartment(r.Type, rid))
}

// addVersion saves r to the history, and for the webhooks that want to know. patients are the row numbers of the patients it belongs to.
func (t *Tx) addVersion(ctx context.Context, rid int64, r Record, patients []int64) error {
	var content []byte
	var dict *int
	if !r.Deleted() {
		c, err := t.codecs.newest(ctx, t.tx)
		if err != nil {
			return err
		}
		if content, err = c.compress(r.Content); err != nil {
			return err
		}
		dict = &c.id
	}
	tag, err := t.tx.Exec(ctx, `
		WITH version AS (
			INSERT INTO resource_version (tenant_id, rid, version_id, res_type, last_updated, method, content, dict_id, patients)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		)
		INSERT INTO webhook_delivery (tenant_id, webhook_id, res_type, res_id, version_id, method, changed_at)
		SELECT $1, webhook_id, $4, $10, $3, $6, $5 FROM webhook WHERE tenant_id = $1 AND active AND (types = '{}' OR $4 = ANY(types))`,
		t.tenant, rid, r.Version, r.Type, r.LastUpdated, r.Method, content, dict, patients, r.ID)
	t.notify = t.notify || tag.RowsAffected() > 0
	return err
}

// prepareIndex finds everything needed to save the search values of r.
func (t *Tx) prepareIndex(ctx context.Context, r Record, d Document) (*indexer, error) {
	ids := d.Patients
	if r.Type == "Patient" { // a patient may refer to itself, even before it is saved
		ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == r.ID })
	}
	patients, err := t.lockPatients(ctx, ids)
	if err != nil {
		return nil, err
	}
	values, err := t.withOwn(r.Type, d)
	if err != nil {
		return nil, err
	}
	return t.prepareIndexer(ctx, values, patients)
}

// lockPatients makes sure every patient in ids exists, and keeps them from being
// deleted until this transaction ends. It returns their row numbers. A patient that
// the caller may not reach is treated as one that does not exist.
func (t *Tx) lockPatients(ctx context.Context, ids []string) (map[string]int64, error) {
	found := map[string]int64{}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 {
		return found, nil
	}
	args := []any{t.tenant, ids}
	rows, err := t.tx.Query(ctx, `
		SELECT r.id, r.rid FROM resource r WHERE r.tenant_id = $1 AND r.res_type = 'Patient' AND r.id = ANY($2) AND NOT r.deleted`+
		t.access.onlyPatients(adder(&args))+` ORDER BY r.rid FOR KEY SHARE`, args...)
	if err != nil {
		return nil, err
	}
	var id string
	var rid int64
	if _, err := pgx.ForEachRow(rows, []any{&id, &rid}, func() error { found[id] = rid; return nil }); err != nil {
		return nil, err
	}
	if len(found) != len(ids) {
		return nil, ErrMissingReference
	}
	return found, nil
}

// prepare adds the id and version to the resource and fills r.Content.
// Any version details the client sent are replaced; the rest of meta is kept.
func prepare(r *Record, o fhir.Object) (err error) {
	meta, _ := o["meta"].(fhir.Object)
	meta = maps.Clone(meta)
	if meta == nil {
		meta = fhir.Object{}
	}
	meta["versionId"] = fmt.Sprint(r.Version)
	meta["lastUpdated"] = r.LastUpdated.Format("2006-01-02T15:04:05.000Z07:00")
	o["id"], o["meta"] = r.ID, meta
	r.Content, err = fhir.Marshal(o)
	return err
}
