package store

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/search"
)

// Emergency access lets a user reach one more patient for some hours. See
// docs/design/0006-emergency-access.md. What it lets them reach is decided in access.go.

var (
	// ErrNoEmergency means that none of the caller's teams allows emergency access.
	ErrNoEmergency = errors.New("the caller may not use emergency access")
	// ErrTooManyEmergencies means that the caller has asked for too many patients in a day.
	ErrTooManyEmergencies = errors.New("too many emergencies")
	// ErrManyPatients means that several patients have the same identifier.
	ErrManyPatients = errors.New("several patients have this identifier")
)

// MaxEmergencies is how often one user can ask in 24 hours, whether or not the patient exists.
// Without a limit, somebody could go through all patients.
var MaxEmergencies = 50

// UnknownPatient marks the audit record of a request for a patient who was not found, so that it counts.
const UnknownPatient = "result=unknown-patient"

// Emergency is what a user asks for. The patient is given by ID or by an identifier.
type Emergency struct {
	ID            string // of the patient; StartEmergency sets it
	System, Value string // an identifier. Without a system, it can be in any
	Reason        string
}

// Emergencies are running for the caller of a request.
const callerEmergencies = `SELECT e.patient_rid, r.id FROM access_emergency e JOIN resource r ON r.tenant_id = $1 AND r.rid = e.patient_rid
	WHERE e.tenant_id = $1 AND e.issuer = $2 AND e.subject = $3 AND e.ends_at > now()`

// StartEmergency lets the caller reach a patient from the next request on, and returns until when.
func (t *Tx) StartEmergency(ctx context.Context, e *Emergency, issuer, subject, client string) (id string, until time.Time, err error) {
	hours := 0
	for _, x := range t.access.teams {
		hours = max(hours, x.emergencyHours)
	}
	if hours == 0 { // first, so that nobody else learns which patients exist
		return "", until, ErrNoEmergency
	}
	// One at a time for each user, or the limit could be passed.
	if err := t.LockCondition(ctx, "emergency "+issuer+" "+subject); err != nil {
		return "", until, err
	}
	var used int
	err = t.tx.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE tenant_id = $1 AND issuer = $2 AND subject = $3 AND action = 'emergency-access'
		AND occurred_at > $4 AND (outcome = 'success' OR query = $5)`, t.tenant, issuer, subject, time.Now().Add(-24*time.Hour), UnknownPatient).Scan(&used)
	if err != nil {
		return "", until, err
	}
	if used >= MaxEmergencies {
		return "", until, ErrTooManyEmergencies
	}
	if e.ID == "" {
		if e.ID, err = t.patientByIdentifier(ctx, e.System, e.Value); err != nil {
			return "", until, err
		}
	}
	err = t.tx.QueryRow(ctx, `INSERT INTO access_emergency (tenant_id, issuer, subject, client_id, patient_rid, reason, ends_at)
		SELECT $1, $2, $3, $4, rid, $5, now() + make_interval(hours => $6) FROM resource
		WHERE tenant_id = $1 AND res_type = 'Patient' AND id = $7 AND NOT deleted RETURNING emergency_id::text, ends_at`,
		t.tenant, issuer, subject, client, e.Reason, hours, e.ID).Scan(&id, &until)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	if err == nil {
		t.access.emergencies = append(t.access.emergencies, e.ID) // for the audit
	}
	return id, until, err
}

var searchEscaper = strings.NewReplacer(`\`, `\\`, `,`, `\,`, `|`, `\|`, `$`, `\$`)

// patientByIdentifier looks among all patients of the tenant, whoever the caller is.
func (t *Tx) patientByIdentifier(ctx context.Context, system, value string) (string, error) {
	text := searchEscaper.Replace(value)
	if system != "" {
		text = searchEscaper.Replace(system) + "|" + text
	}
	q, err := search.Parse("Patient", url.Values{"identifier": {text}}, "", time.UTC, time.Now())
	if err != nil {
		return "", err
	}
	q.Count = 2 // enough to know that there is more than one
	defer func(was access) { t.access = was }(t.access)
	t.access = access{all: true}
	found, err := t.Search(ctx, q)
	switch {
	case err != nil:
		return "", err
	case len(found.Matches) == 0:
		return "", ErrNotFound
	case len(found.Matches) > 1:
		return "", ErrManyPatients
	}
	return found.Matches[0].ID, nil
}
