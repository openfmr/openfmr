package store

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/openfmr/openfmr/internal/fhir"
)

// An export is one tenant in a file: compressed lines of JSON, in this order. It has what people
// entered and what happened, but not the search index, which is made again from the records.
// So a later version of OpenFMR can read it too.
const exportFormat = 1

// maxLine is far above the largest record, and keeps a damaged file from filling the memory.
const maxLine = 64 << 20

// line is one line of an export. Exactly one of the fields is set.
type line struct {
	Tenant    *exportedTenant    `json:"tenant,omitempty"`
	Issuer    *exportedIssuer    `json:"issuer,omitempty"`
	Package   *exportedPackage   `json:"package,omitempty"`
	Record    *exportedRecord    `json:"record,omitempty"`
	Version   *exportedVersion   `json:"version,omitempty"`
	User      *exportedUser      `json:"user,omitempty"`
	Team      *exportedTeam      `json:"team,omitempty"`
	Emergency *exportedEmergency `json:"emergency,omitempty"`
	Event     *exportedEvent     `json:"event,omitempty"`
	End       *exportedEnd       `json:"end,omitempty"`
}

type exportedTenant struct {
	Format              int
	Slug, Name          string
	Timezone, Status    string
	RefuseProfileErrors bool
	AuditDays           *int     // nil means for ever
	Follows             []string `json:",omitempty"`
	PublicMetadata      bool     `json:",omitempty"`
	CreatedAt           time.Time
	Address             string // the FHIR address, which records can contain
	ExportedAt          time.Time
}

type exportedIssuer struct {
	Issuer, Audience, PatientClaim string
	TeamClaim                      string `json:",omitempty"`
	AllPatients                    bool
}

// exportedPackage names a package that the tenant chose. The package itself is not in the file.
type exportedPackage struct {
	Name, Version string
	Checksum      []byte
}

// exportedRecord comes before all versions, because these name patients that can come later.
type exportedRecord struct {
	Type, ID    string
	Version     int64 // the current one
	LastUpdated time.Time
}

type exportedVersion struct {
	Type, ID    string
	Version     int64
	LastUpdated time.Time
	Method      string
	Content     *string  // exactly as it was saved; nil for a deletion
	Patients    []string // nil means unknown
}

type exportedUser struct {
	Issuer, Subject string
	AllPatients     bool
	Patients        []string
}

// exportedTeam comes after the users, who are its members.
type exportedTeam struct {
	Name           string
	KeepDays       int
	NewPatients    bool
	EmergencyHours int `json:",omitempty"`
	Sources        []teamSource
	Users          []teamMember
	Patients       []string
}

type teamSource struct{ Kind, Target string }

type teamMember struct{ Issuer, Subject string }

// exportedEmergency is one use of emergency access.
type exportedEmergency struct{ EmergencyInfo }

type exportedEvent struct {
	ID                         string
	At                         time.Time
	RequestID, Issuer, Subject string
	ClientID, SourceIP         *string
	Action, Outcome            string
	Type, Record               *string
	Version                    *int64
	Query                      *string
	Patients                   []string
	Teams                      []string `json:",omitempty"`
	Emergency                  bool     `json:",omitempty"`
}

type exportedEnd struct {
	Counts ExportCounts
	SHA256 string // of all lines before this one
}

// ExportCounts says how much is in an export.
type ExportCounts struct{ Records, Versions, Users, Teams, Emergencies, Events int }

// ---- Writing ----

type exportWriter struct {
	out  io.Writer
	hash hash.Hash
}

func (w *exportWriter) write(l line) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	w.hash.Write(b)
	_, err = w.out.Write(b)
	return err
}

// ExportTenant writes everything about one tenant to out, as it was at one moment. The server can
// go on working. The export is saved in the tenant's audit, after the events that are in the file.
// Unless the error is nil, the file must not be used.
func ExportTenant(ctx context.Context, conn *pgx.Conn, slug, publicURL string, out io.Writer) (n ExportCounts, err error) {
	z := gzip.NewWriter(out)
	w := &exportWriter{z, sha256.New()}
	err = asTenantWith(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, slug, func(tx pgx.Tx, tenant int) error {
		e := &exporter{ctx: ctx, tx: tx, tenant: tenant, w: w, n: &n}
		for _, part := range []func() error{
			func() error { return e.settings(publicURL) }, e.records, e.versions, e.users, e.teams, e.emergencies, e.events,
		} {
			if err := part(); err != nil {
				return err
			}
		}
		if err := w.write(line{End: &exportedEnd{n, hex.EncodeToString(w.hash.Sum(nil))}}); err != nil {
			return err
		}
		if err := z.Close(); err != nil {
			return err
		}
		return commandAudit(ctx, tx, tenant, "tenant-export", "")
	})
	return n, err
}

type exporter struct {
	ctx    context.Context
	tx     pgx.Tx
	tenant int
	w      *exportWriter
	n      *ExportCounts
}

// each reads every row into targets, and writes the line that row makes from them.
func (e *exporter) each(count *int, sql string, targets []any, row func() (line, error)) error {
	rows, err := e.tx.Query(e.ctx, sql, e.tenant)
	if err != nil {
		return err
	}
	_, err = pgx.ForEachRow(rows, targets, func() error {
		l, err := row()
		if err != nil {
			return err
		}
		if count != nil {
			*count++
		}
		return e.w.write(l)
	})
	return err
}

func (e *exporter) settings(publicURL string) error {
	t := exportedTenant{Format: exportFormat, ExportedAt: time.Now().UTC()}
	err := e.each(nil, `SELECT slug, name, timezone, status, refuse_profile_errors, audit_days, follows, public_metadata, created_at FROM tenant WHERE tenant_id = $1`,
		[]any{&t.Slug, &t.Name, &t.Timezone, &t.Status, &t.RefuseProfileErrors, &t.AuditDays, &t.Follows, &t.PublicMetadata, &t.CreatedAt}, func() (line, error) {
			t.Address = tenantBase(publicURL, t.Slug)
			return line{Tenant: &t}, nil
		})
	if err != nil {
		return err
	}
	var i exportedIssuer
	err = e.each(nil, `SELECT issuer, audience, patient_claim, team_claim, all_patients FROM tenant_issuer WHERE tenant_id = $1 ORDER BY issuer`,
		[]any{&i.Issuer, &i.Audience, &i.PatientClaim, &i.TeamClaim, &i.AllPatients}, func() (line, error) { return line{Issuer: &i}, nil })
	if err != nil {
		return err
	}
	var p exportedPackage
	return e.each(nil, `SELECT p.name, p.version, p.checksum FROM package p JOIN tenant_package t USING (package_id)
		WHERE t.tenant_id = $1 AND t.chosen ORDER BY p.name, p.version`,
		[]any{&p.Name, &p.Version, &p.Checksum}, func() (line, error) { return line{Package: &p}, nil })
}

func (e *exporter) records() error {
	var r exportedRecord
	return e.each(&e.n.Records, `SELECT res_type, id, version_id, last_updated FROM resource WHERE tenant_id = $1 ORDER BY rid`,
		[]any{&r.Type, &r.ID, &r.Version, &r.LastUpdated}, func() (line, error) { return line{Record: &r}, nil })
}

func (e *exporter) versions() error {
	codecs, err := allCodecs(e.ctx, e.tx) // now, because the connection is busy while rows are read
	if err != nil {
		return err
	}
	var v exportedVersion
	var content []byte
	var dict *int
	var known *int
	return e.each(&e.n.Versions, `
		SELECT v.res_type, r.id, v.version_id, v.last_updated, v.method, v.content, v.dict_id, cardinality(v.patients),
			ARRAY(SELECT p.id FROM resource p WHERE p.tenant_id = $1 AND p.rid = ANY(v.patients) ORDER BY p.id)
		FROM resource_version v JOIN resource r USING (tenant_id, rid)
		WHERE v.tenant_id = $1 ORDER BY v.rid, v.version_id`,
		[]any{&v.Type, &v.ID, &v.Version, &v.LastUpdated, &v.Method, &content, &dict, &known, &v.Patients}, func() (line, error) {
			v.Content = nil
			if dict != nil {
				b, err := codecs.byID[*dict].decompress(content)
				if err != nil {
					return line{}, fmt.Errorf("%s/%s version %d: %w", v.Type, v.ID, v.Version, err)
				}
				text := string(b)
				v.Content = &text
			}
			if known == nil {
				v.Patients = nil
			} else if len(v.Patients) != *known {
				return line{}, fmt.Errorf("%s/%s version %d belongs to a patient that is missing", v.Type, v.ID, v.Version)
			}
			return line{Version: &v}, nil
		})
}

func (e *exporter) users() error {
	var u exportedUser
	return e.each(&e.n.Users, `
		SELECT u.issuer, u.subject, u.all_patients, ARRAY(SELECT r.id FROM access_patient a JOIN resource r ON r.tenant_id = $1 AND r.rid = a.patient_rid
			WHERE a.tenant_id = $1 AND a.user_id = u.user_id ORDER BY r.id)
		FROM access_user u WHERE u.tenant_id = $1 ORDER BY u.issuer, u.subject`,
		[]any{&u.Issuer, &u.Subject, &u.AllPatients, &u.Patients}, func() (line, error) { return line{User: &u}, nil })
}

func (e *exporter) teams() error {
	var x exportedTeam
	var sources, users []byte
	return e.each(&e.n.Teams, `SELECT t.name, t.keep_days, t.new_patients, t.emergency_hours, `+teamDetails+` FROM access_team t WHERE t.tenant_id = $1 ORDER BY t.name`,
		[]any{&x.Name, &x.KeepDays, &x.NewPatients, &x.EmergencyHours, &sources, &users, &x.Patients}, func() (line, error) {
			x.Sources, x.Users = nil, nil // not the lists of the team before
			return line{Team: &x}, errors.Join(json.Unmarshal(sources, &x.Sources), json.Unmarshal(users, &x.Users))
		})
}

func (e *exporter) emergencies() error {
	var x exportedEmergency
	return e.each(&e.n.Emergencies, emergencyInfo+`ORDER BY e.started_at, e.emergency_id`,
		[]any{&x.ID, &x.Issuer, &x.User, &x.ClientID, &x.Patient, &x.Reason, &x.Started, &x.Ends, &x.Reviewed, &x.ReviewedBy, &x.Note},
		func() (line, error) { return line{Emergency: &x}, nil })
}

func (e *exporter) events() error {
	var v exportedEvent
	return e.each(&e.n.Events, `
		SELECT audit_id::text, occurred_at, request_id, issuer, subject, client_id, source_ip::text, action, outcome, res_type, res_id, version_id, query, coalesce(p.ids, '{}'), teams, emergency
		FROM audit_event e LEFT JOIN (
			SELECT occurred_at, audit_id, array_agg(patient_id ORDER BY patient_id) AS ids FROM audit_patient WHERE tenant_id = $1 GROUP BY 1, 2
		) p USING (occurred_at, audit_id)
		WHERE e.tenant_id = $1 ORDER BY occurred_at, audit_id`,
		[]any{&v.ID, &v.At, &v.RequestID, &v.Issuer, &v.Subject, &v.ClientID, &v.SourceIP, &v.Action, &v.Outcome, &v.Type, &v.Record, &v.Version, &v.Query, &v.Patients, &v.Teams, &v.Emergency},
		func() (line, error) { return line{Event: &v}, nil })
}

func allCodecs(ctx context.Context, tx pgx.Tx) (*codecs, error) {
	c := &codecs{byID: map[int]*codec{}}
	rows, err := tx.Query(ctx, `SELECT dict_id FROM compression_dict`)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, err := c.get(ctx, tx, id); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// ---- Reading ----

var errDamaged = errors.New("the file is damaged or incomplete")

// readExport calls each for every line but the last, and returns nil only if the file is complete.
func readExport(in io.Reader, each func(line) error) error {
	z, err := gzip.NewReader(in)
	if err != nil {
		return errors.New("this is not an export made by OpenFMR")
	}
	r := bufio.NewReaderSize(z, 1<<20)
	sum := sha256.New()
	for first := true; ; first = false {
		b, err := readLine(r)
		if err != nil {
			return err
		}
		var l line
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields() // a newer version may have added something that must not be lost
		if err := d.Decode(&l); err != nil {
			if first {
				return errors.New("this is not an export that this version of OpenFMR can read")
			}
			return errDamaged
		}
		switch {
		case first && (l.Tenant == nil || l.Tenant.Format != exportFormat):
			return errors.New("this is not an export that this version of OpenFMR can read")
		case l.End != nil:
			if l.End.SHA256 != hex.EncodeToString(sum.Sum(nil)) {
				return errDamaged
			}
			if _, err := r.ReadByte(); err != io.EOF { // this also checks the sum of the compressed file
				return errDamaged
			}
			return each(l)
		}
		sum.Write(b)
		if err := each(l); err != nil {
			return err
		}
	}
}

func readLine(r *bufio.Reader) ([]byte, error) {
	var b []byte
	for {
		part, err := r.ReadSlice('\n')
		b = append(b, part...)
		if err == nil {
			return b, nil
		}
		if err != bufio.ErrBufferFull || len(b) > maxLine {
			return nil, errDamaged
		}
	}
}

// Restored says what [RestoreTenant] did.
type Restored struct {
	Slug string
	ExportCounts
	// OldAddress is where the records come from, if that differs. OldLinks is how many records
	// contain it. These point to the old server, and not to the restored records.
	OldAddress string
	OldLinks   int
}

// RestoreTenant makes a new tenant from an export. It saves everything or nothing. With an empty slug
// the tenant gets the name it had. The connection must be the owner role.
func RestoreTenant(ctx context.Context, conn *pgx.Conn, in io.Reader, slug, publicURL string) (Restored, error) {
	r := &restorer{ctx: ctx, publicURL: publicURL}
	r.done.Slug = slug
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		// The packages of a tenant must not change while its own are worked out.
		if err := lockPackages(ctx, tx); err != nil {
			return err
		}
		r.tx = tx
		if err := readExport(in, r.line); err != nil {
			return err
		}
		return r.finish()
	})
	return r.done, err
}

type restorer struct {
	ctx       context.Context
	tx        pgx.Tx
	publicURL string
	done      Restored
	expected  ExportCounts

	tenant int
	base   string
	zone   *time.Location
	codec  *codec

	analyzed bool // the records are in, and PostgreSQL knows how many

	batch *pgx.Batch
	size  int // of the texts in the batch
}

func (r *restorer) queue(size int, sql string, args ...any) error {
	// Each statement must change exactly one row. Anything else means that the file does not fit together.
	r.batch.Queue(sql, append([]any{r.tenant}, args...)...).Exec(func(tag pgconn.CommandTag) error {
		if tag.RowsAffected() != 1 {
			return errDamaged
		}
		return nil
	})
	if r.size += size; r.batch.Len() >= 500 || r.size > 8<<20 {
		return r.flush()
	}
	return nil
}

func (r *restorer) flush() error {
	if r.batch.Len() == 0 {
		return nil
	}
	err := r.tx.SendBatch(r.ctx, r.batch).Close()
	r.batch, r.size = &pgx.Batch{}, 0
	return err
}

// analyze makes PostgreSQL count the rows that this transaction added. Without that it takes
// them for a few, picks the wrong index, and reads the whole tenant for every row.
func (r *restorer) analyze(table string) error {
	if err := r.flush(); err != nil {
		return err
	}
	_, err := r.tx.Exec(r.ctx, `ANALYZE `+table)
	return err
}

func (r *restorer) line(l line) error {
	n := &r.done.ExportCounts
	switch {
	case l.Tenant != nil:
		if r.tenant != 0 {
			return errDamaged
		}
		return r.create(l.Tenant)
	case l.Issuer != nil:
		i := l.Issuer
		return r.queue(0, `INSERT INTO tenant_issuer (tenant_id, issuer, audience, patient_claim, all_patients, team_claim) VALUES ($1, $2, $3, $4, $5, $6)`,
			i.Issuer, i.Audience, i.PatientClaim, i.AllPatients, i.TeamClaim)
	case l.Package != nil:
		return r.usePackage(l.Package)
	case l.Record != nil:
		n.Records++
		x := l.Record
		if !fhir.IsType(x.Type) {
			return fmt.Errorf("this version of OpenFMR does not store %s records", x.Type)
		}
		// It looks deleted until its current version comes.
		return r.queue(0, `INSERT INTO resource (tenant_id, res_type, id, version_id, last_updated, deleted) VALUES ($1, $2, $3, $4, $5, true)`,
			x.Type, x.ID, x.Version, x.LastUpdated)
	case l.Version != nil:
		n.Versions++
		if !r.analyzed {
			if err := r.analyze("resource"); err != nil {
				return err
			}
			r.analyzed = true
		}
		return r.version(l.Version)
	case l.User != nil:
		n.Users++
		u := l.User
		return r.queue(0, `
			WITH u AS (INSERT INTO access_user (tenant_id, issuer, subject, all_patients) VALUES ($1, $2, $3, $4) RETURNING user_id),
			p AS (INSERT INTO access_patient (tenant_id, user_id, patient_rid)
				SELECT $1, user_id, rid FROM u, resource WHERE tenant_id = $1 AND res_type = 'Patient' AND id = ANY($5::text[]) RETURNING 1)
			SELECT FROM u WHERE (SELECT count(*) FROM p) = cardinality($5::text[])`, u.Issuer, u.Subject, u.AllPatients, orEmpty(u.Patients))
	case l.Team != nil:
		n.Teams++
		return r.team(l.Team)
	case l.Emergency != nil:
		n.Emergencies++
		x := l.Emergency
		return r.queue(0, `INSERT INTO access_emergency (tenant_id, emergency_id, issuer, subject, client_id, patient_rid, reason, started_at, ends_at, reviewed_at, reviewed_by, note)
			SELECT $1, $2::text::uuid, $3, $4, $5, rid, $7, $8, $9, $10, $11, $12 FROM resource WHERE tenant_id = $1 AND res_type = 'Patient' AND id = $6`,
			x.ID, x.Issuer, x.User, x.ClientID, x.Patient, x.Reason, x.Started, x.Ends, x.Reviewed, x.ReviewedBy, x.Note)
	case l.Event != nil:
		n.Events++
		e := l.Event
		return r.queue(0, `
			WITH p AS (INSERT INTO audit_patient (tenant_id, occurred_at, audit_id, patient_id) SELECT $1, $3, $2::text::uuid, unnest($15::text[]))
			INSERT INTO audit_event (tenant_id, audit_id, occurred_at, request_id, issuer, subject, client_id, source_ip, action, outcome, res_type, res_id, version_id, query, teams, emergency)
			VALUES ($1, $2::text::uuid, $3, $4, $5, $6, $7, $8::text::inet, $9, $10, $11, $12, $13, $14, $16, $17)`,
			e.ID, e.At, e.RequestID, e.Issuer, e.Subject, e.ClientID, e.SourceIP, e.Action, e.Outcome, e.Type, e.Record, e.Version, e.Query, orEmpty(e.Patients), e.Teams, e.Emergency)
	case l.End != nil:
		r.expected = l.End.Counts
		return r.flush()
	}
	return errDamaged
}

func (r *restorer) team(x *exportedTeam) error {
	if err := r.flush(); err != nil { // its members
		return err
	}
	var id int
	err := r.tx.QueryRow(r.ctx, `INSERT INTO access_team (tenant_id, name, keep_days, new_patients, emergency_hours) VALUES ($1, $2, $3, $4, $5) RETURNING team_id`,
		r.tenant, x.Name, x.KeepDays, x.NewPatients, x.EmergencyHours).Scan(&id)
	if err != nil {
		return err
	}
	for _, s := range x.Sources {
		if err := r.queue(0, `INSERT INTO access_team_source (tenant_id, team_id, kind, target) VALUES ($1, $2, $3, $4)`, id, s.Kind, s.Target); err != nil {
			return err
		}
	}
	for _, u := range x.Users {
		tag, err := r.tx.Exec(r.ctx, `INSERT INTO access_team_user (tenant_id, team_id, user_id)
			SELECT $1, $2, user_id FROM access_user WHERE tenant_id = $1 AND issuer = $3 AND subject = $4`, r.tenant, id, u.Issuer, u.Subject)
		if err != nil {
			return err
		} else if tag.RowsAffected() != 1 {
			return errDamaged
		}
	}
	tag, err := r.tx.Exec(r.ctx, `INSERT INTO access_team_patient (tenant_id, team_id, patient_rid)
		SELECT $1, $2, rid FROM resource WHERE tenant_id = $1 AND res_type = 'Patient' AND id = ANY($3)`, r.tenant, id, orEmpty(x.Patients))
	if err == nil && int(tag.RowsAffected()) != len(x.Patients) {
		err = errDamaged
	}
	return err
}

func orEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

func (r *restorer) create(t *exportedTenant) (err error) {
	if r.done.Slug == "" {
		r.done.Slug = t.Slug
	}
	if r.zone, err = time.LoadLocation(t.Timezone); err != nil {
		return errDamaged
	}
	r.base = tenantBase(r.publicURL, r.done.Slug)
	if t.Address != r.base {
		r.done.OldAddress = t.Address
	}
	err = r.tx.QueryRow(r.ctx, `INSERT INTO tenant (slug, name, timezone, status, refuse_profile_errors, audit_days, created_at, follows, public_metadata)
		VALUES ($1, $2, $3, $4, $5, $6, $7, coalesce($8::text[], '{}'), $9) ON CONFLICT (slug) DO NOTHING RETURNING tenant_id`,
		r.done.Slug, t.Name, t.Timezone, t.Status, t.RefuseProfileErrors, t.AuditDays, t.CreatedAt, t.Follows, t.PublicMetadata).Scan(&r.tenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("there is a tenant called %q already; choose another name with -slug", r.done.Slug)
	} else if err != nil {
		return err
	}
	if _, err := r.tx.Exec(r.ctx, `SELECT set_config('app.tenant_id', $1::int::text, true)`, r.tenant); err != nil {
		return err
	}
	r.batch = &pgx.Batch{}
	r.codec, err = (&codecs{byID: map[int]*codec{}}).newest(r.ctx, r.tx)
	return err
}

func (r *restorer) usePackage(p *exportedPackage) error {
	var checksum []byte
	err := r.tx.QueryRow(r.ctx, `SELECT checksum FROM package WHERE name = $1 AND version = $2`, p.Name, p.Version).Scan(&checksum)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("the tenant uses the package %s@%s; add it first with \"openfmr package add\"", p.Name, p.Version)
	} else if err != nil {
		return err
	}
	if !bytes.Equal(checksum, p.Checksum) {
		return fmt.Errorf("the package %s@%s here is not the one that the tenant used", p.Name, p.Version)
	}
	return r.queue(0, `INSERT INTO tenant_package (tenant_id, package_id, chosen) SELECT $1, package_id, true FROM package WHERE name = $2 AND version = $3`,
		p.Name, p.Version)
}

func (r *restorer) version(v *exportedVersion) error {
	var content []byte
	var dict *int
	size := 0
	if v.Content != nil {
		if r.done.OldAddress != "" && strings.Contains(*v.Content, `"`+r.done.OldAddress+`/`) {
			r.done.OldLinks++
		}
		var err error
		if content, err = r.codec.compress([]byte(*v.Content)); err != nil {
			return err
		}
		dict, size = &r.codec.id, len(content)+len(*v.Content)
	}
	err := r.queue(size, `
		INSERT INTO resource_version (tenant_id, rid, version_id, res_type, last_updated, method, content, dict_id, patients)
		SELECT $1, rid, $4, $2, $5, $6, $7, $8, p.rids FROM resource,
			(SELECT CASE WHEN $9::text[] IS NOT NULL THEN ARRAY(SELECT rid FROM resource
				WHERE tenant_id = $1 AND res_type = 'Patient' AND id = ANY($9) ORDER BY rid) END AS rids) p
		WHERE tenant_id = $1 AND res_type = $2 AND id = $3 AND ($9 IS NULL OR cardinality(p.rids) = cardinality($9))`,
		v.Type, v.ID, v.Version, v.LastUpdated, v.Method, content, dict, v.Patients)
	if err != nil || v.Content == nil {
		return err
	}
	// An old version changes no row. If the current one is missing, finish notices.
	r.batch.Queue(`UPDATE resource SET deleted = false, content = $5::text::jsonb
		WHERE tenant_id = $1 AND res_type = $2 AND id = $3 AND version_id = $4`, r.tenant, v.Type, v.ID, v.Version, *v.Content)
	return nil
}

// finish checks that nothing is missing, and makes the search index.
func (r *restorer) finish() error {
	if r.done.ExportCounts != r.expected {
		return errDamaged
	}
	if err := r.analyze("resource, resource_version"); err != nil {
		return err
	}
	// Every record has all its versions, and the last one is the current one.
	var wrong int
	err := r.tx.QueryRow(r.ctx, `
		SELECT count(*) FROM resource r LEFT JOIN (
			SELECT rid, count(*) AS n, max(version_id) AS last, (array_agg(method ORDER BY version_id DESC))[1] = 'DELETE' AS deleted
			FROM resource_version WHERE tenant_id = $1 GROUP BY rid) v USING (rid)
		WHERE r.tenant_id = $1 AND (v.n, v.last, v.deleted) IS DISTINCT FROM (r.version_id, r.version_id, r.deleted)`, r.tenant).Scan(&wrong)
	if err != nil {
		return err
	}
	if wrong > 0 {
		return errDamaged
	}
	if err := refreshTenant(r.ctx, r.tx, r.tenant); err != nil {
		return err
	}
	params, err := loadSearchParams(r.ctx, r.tx)
	if err != nil {
		return err
	}
	t := &Tx{tx: r.tx, tenant: r.tenant, params: params, access: access{all: true}}
	if t.own, err = loadOwn(r.ctx, r.tx, r.tenant); err != nil {
		return err
	}
	rows, err := r.tx.Query(r.ctx, `SELECT DISTINCT res_type FROM resource WHERE tenant_id = $1`, r.tenant)
	if err != nil {
		return err
	}
	types, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	slices.Sort(types)
	for _, typ := range types {
		for last, more := int64(0), true; more; {
			n, err := t.reindexSome(r.ctx, typ, r.base, r.zone, &last, true)
			if err != nil {
				return err
			}
			more = n > 0
		}
	}
	if _, err := r.tx.Exec(r.ctx, `UPDATE tenant_search_param SET status = 'ready' WHERE tenant_id = $1 AND status = 'new'`, r.tenant); err != nil {
		return err
	}
	return commandAudit(r.ctx, r.tx, r.tenant, "tenant-restore", "")
}

// tenantBase is the FHIR address of a tenant.
func tenantBase(publicURL, slug string) string {
	return strings.TrimSuffix(publicURL, "/") + "/" + slug + "/fhir"
}
