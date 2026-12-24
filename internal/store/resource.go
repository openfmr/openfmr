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
}

// Create saves a new resource under an id chosen by the server.
// It adds the id and version to d.Object.
func (t *Tx) Create(ctx context.Context, resourceType string, d Document) (Record, error) {
	r := Record{Type: resourceType, ID: newID(), Version: 1, LastUpdated: now(), Method: "POST"}
	created, err := t.insert(ctx, &r, d)
	if err == nil && !created {
		err = errors.New("store: new id is already in use")
	}
	return r, err
}

// Update saves a new version of a resource, or creates it if the id is unused.
// With ifMatch, it only succeeds when that is still the current version.
func (t *Tx) Update(ctx context.Context, resourceType, id string, d Document, ifMatch *int64) (r Record, created bool, err error) {
	r = Record{Type: resourceType, ID: id, Method: "PUT"}
	for range 3 {
		h, err := t.lock(ctx, resourceType, id)
		if errors.Is(err, ErrNotFound) {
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
		if err := t.saveIndex(ctx, h.rid, resourceType, x); err != nil {
			return r, false, err
		}
		return r, h.deleted, t.addVersion(ctx, h.rid, r)
	}
	return r, false, ErrVersionConflict
}

// Delete marks a resource as deleted. Its history stays.
// Deleting it again changes nothing and returns the existing deletion.
func (t *Tx) Delete(ctx context.Context, resourceType, id string, ifMatch *int64) (Record, error) {
	r := Record{Type: resourceType, ID: id, Method: "DELETE"}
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
	return r, t.addVersion(ctx, h.rid, r)
}

// Read returns the current version. A deleted resource returns [ErrDeleted] and its last version number.
func (t *Tx) Read(ctx context.Context, resourceType, id string) (Record, error) {
	r := Record{Type: resourceType, ID: id}
	err := t.tx.QueryRow(ctx, `
		SELECT version_id, last_updated, content::text FROM resource
		WHERE tenant_id = $1 AND res_type = $2 AND id = $3`, t.tenant, resourceType, id).
		Scan(&r.Version, &r.LastUpdated, &r.Content)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	if err == nil && r.Deleted() {
		return r, ErrDeleted
	}
	return r, err
}

// ReadVersion returns one version exactly as it was saved.
func (t *Tx) ReadVersion(ctx context.Context, resourceType, id string, version int64) (Record, error) {
	list, _, err := t.versions(ctx, resourceType, id, version+1, 1)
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
// With before above 0, it returns only versions older than that one.
func (t *Tx) History(ctx context.Context, resourceType, id string, before int64, limit int) ([]Record, int, error) {
	return t.versions(ctx, resourceType, id, before, limit)
}

func (t *Tx) versions(ctx context.Context, resourceType, id string, before int64, limit int) ([]Record, int, error) {
	var rid int64
	var total int
	err := t.tx.QueryRow(ctx, `
		SELECT rid, version_id FROM resource WHERE tenant_id = $1 AND res_type = $2 AND id = $3`,
		t.tenant, resourceType, id).Scan(&rid, &total) // versions are numbered 1, 2, 3 with no gaps
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, ErrNotFound
	} else if err != nil {
		return nil, 0, err
	}
	rows, err := t.tx.Query(ctx, `
		SELECT version_id, last_updated, method, content, dict_id FROM resource_version
		WHERE tenant_id = $1 AND rid = $2 AND ($3::bigint <= 0 OR version_id < $3)
		ORDER BY version_id DESC LIMIT $4`, t.tenant, rid, before, limit)
	if err != nil {
		return nil, 0, err
	}
	var list []Record
	var dicts []*int
	r := Record{Type: resourceType, ID: id}
	var dict *int
	_, err = pgx.ForEachRow(rows, []any{&r.Version, &r.LastUpdated, &r.Method, &r.Content, &dict}, func() error {
		list, dicts = append(list, r), append(dicts, dict)
		r.Content, dict = nil, nil
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	for i := range list {
		if dicts[i] == nil {
			continue
		}
		c, err := t.codecs.get(ctx, t.tx, *dicts[i])
		if err != nil {
			return nil, 0, err
		}
		if list[i].Content, err = c.decompress(list[i].Content); err != nil {
			return nil, 0, fmt.Errorf("version %d: %w", list[i].Version, err)
		}
	}
	return list, total, nil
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
	err = t.tx.QueryRow(ctx, `
		SELECT rid, version_id, last_updated, deleted FROM resource
		WHERE tenant_id = $1 AND res_type = $2 AND id = $3 FOR UPDATE`, t.tenant, resourceType, id).
		Scan(&h.rid, &h.version, &h.lastUpdated, &h.deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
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
	if err := t.saveIndex(ctx, rid, r.Type, x); err != nil {
		return false, err
	}
	return true, t.addVersion(ctx, rid, *r)
}

func (t *Tx) addVersion(ctx context.Context, rid int64, r Record) error {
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
	_, err := t.tx.Exec(ctx, `
		INSERT INTO resource_version (tenant_id, rid, version_id, res_type, last_updated, method, content, dict_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		t.tenant, rid, r.Version, r.Type, r.LastUpdated, r.Method, content, dict)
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
	return t.newIndexer(ctx, d.Values, patients)
}

// lockPatients makes sure every patient in ids exists, and keeps them from being
// deleted until this transaction ends. It returns their row numbers.
func (t *Tx) lockPatients(ctx context.Context, ids []string) (map[string]int64, error) {
	found := map[string]int64{}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 {
		return found, nil
	}
	rows, err := t.tx.Query(ctx, `
		SELECT id, rid FROM resource WHERE tenant_id = $1 AND res_type = 'Patient' AND id = ANY($2) AND NOT deleted
		ORDER BY rid FOR KEY SHARE`, t.tenant, ids)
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
