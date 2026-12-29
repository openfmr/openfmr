package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/search"
)

// The rules in this file are explained under "Access inside a tenant" in
// docs/design/0001-storage-and-tenancy.md.

var (
	// ErrNoAccess means that no rule gives the caller access to any patient.
	ErrNoAccess = errors.New("no access to this tenant's patients")
	// ErrHidden means the record exists, but not for this caller. The caller must get the same
	// answer as for a record that does not exist. Only the audit record may tell them apart.
	ErrHidden = fmt.Errorf("outside the caller's reach: %w", ErrNotFound)
	// ErrNotAllowed means that a caller who is limited to some patients tried to save something
	// that would belong to none of them.
	ErrNotAllowed = errors.New("not a record of the caller's patients")
)

// Caller is who a transaction works for, as their token describes them.
// The zero value may reach nothing.
type Caller struct {
	Issuer, Subject string

	// AllPatients lets the caller reach every patient if the tenant has no entry for them
	// in access_user. An entry always wins.
	AllPatients bool

	// OnePatient limits the caller to the patient with the id in Patient, whatever else is allowed.
	OnePatient bool
	Patient    string

	// Teams are the names of the teams that the token puts the caller in.
	Teams []string
}

// shared are the types that a limited caller may read, though never change. They describe
// the organisation and its catalogues, not a patient. Every other record that belongs to no
// patient is hidden from limited callers.
var shared = []string{
	"CodeSystem", "ConceptMap", "HealthcareService", "Location", "Medication", "MedicationKnowledge", "Organization",
	"OrganizationAffiliation", "Practitioner", "PractitionerRole", "Questionnaire", "Substance", "ValueSet",
}

// access is what a transaction may reach. The zero value reaches no patient.
type access struct {
	all      bool    // no limit
	patients []int64 // row numbers of the patients it is limited to
	many     bool    // too many to list, so look in access_patient for user, and in teams
	user     int
	teams    []team

	// The patients whom the caller reaches because of an emergency, by row number and by id. They are
	// among patients too, unless there are too many.
	emergencyRows []int64
	emergencies   []string
}

// findAccess works out what a caller may reach. It also sets the tenant for the transaction,
// in the same round trip, so that the check costs almost nothing.
func (t *Tx) findAccess(ctx context.Context, c Caller) error {
	batch := &pgx.Batch{}
	// "true" limits the setting to this transaction, so the next request
	// to use this connection does not inherit it.
	batch.Queue(`SELECT set_config('app.tenant_id', $1::int::text, true)`, t.tenant)
	batch.Queue(`SELECT user_id, all_patients FROM access_user WHERE tenant_id = $1 AND issuer = $2 AND subject = $3`, t.tenant, c.Issuer, c.Subject)
	batch.Queue(callerTeams, t.tenant, c.Issuer, c.Subject, c.Teams)
	batch.Queue(callerEmergencies, t.tenant, c.Issuer, c.Subject)
	batch.Queue(ownKey, t.tenant)
	results := t.tx.SendBatch(ctx, batch)
	_, err := results.Exec()
	var user int
	var all bool
	if err == nil {
		err = results.QueryRow().Scan(&user, &all)
	}
	listed := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	var teams []team
	if err == nil {
		rows, _ := results.Query()
		var x team
		_, err = pgx.ForEachRow(rows, []any{&x.id, &x.name, &x.newPatients, &x.emergencyHours}, func() error { teams = append(teams, x); return nil })
	}
	var emergencyRows []int64
	var emergencies []string
	if err == nil {
		rows, _ := results.Query()
		var rid int64
		var id string
		_, err = pgx.ForEachRow(rows, []any{&rid, &id}, func() error {
			emergencyRows, emergencies = append(emergencyRows, rid), append(emergencies, id)
			return nil
		})
	}
	var own string
	if err == nil {
		err = results.QueryRow().Scan(&own)
	}
	if err := errors.Join(err, results.Close()); err != nil {
		return err
	}
	if err := t.useOwn(ctx, own); err != nil {
		return err
	}

	unlimited := listed && all || !listed && c.AllPatients
	if !listed && !c.AllPatients && len(teams) == 0 {
		return ErrNoAccess
	}
	if unlimited {
		teams = nil // they change nothing
	}
	limits := access{many: true, user: user, teams: teams}
	if c.OnePatient {
		args := []any{t.tenant, c.Patient}
		sql := `SELECT rid FROM resource r WHERE tenant_id = $1 AND res_type = 'Patient' AND id = $2`
		if !unlimited {
			sql += limits.onlyPatients(adder(&args))
		}
		var rid int64
		err := t.tx.QueryRow(ctx, sql, args...).Scan(&rid)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAccess
		}
		// Without the teams, because a patient's own app must not register others.
		t.access = access{patients: []int64{rid}}
		return err
	}
	if unlimited {
		t.access = access{all: true}
		return nil
	}
	// It ends for those who are in no such team any more.
	if slices.ContainsFunc(teams, func(x team) bool { return x.emergencyHours > 0 }) {
		limits.emergencyRows, limits.emergencies = emergencyRows, emergencies
	}
	args := []any{t.tenant, user, MaxLinked + 1}
	sql := `SELECT patient_rid FROM access_patient WHERE tenant_id = $1 AND user_id = $2`
	if len(teams) > 0 {
		sql += ` UNION ALL ` + teamPatients(adder(&args)(limits.teamIDs())+"::int[]")
	}
	rows, err := t.tx.Query(ctx, `SELECT patient_rid FROM (`+sql+`) x LIMIT $3`, args...)
	if err != nil {
		return err
	}
	patients, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	limits.many = len(patients) > MaxLinked // a patient counted twice does no harm
	limits.patients = append(patients, limits.emergencyRows...)
	t.access = limits
	return err
}

func (a *access) teamIDs() []int {
	ids := make([]int, len(a.teams))
	for i, t := range a.teams {
		ids[i] = t.id
	}
	return ids
}

// reaches returns SQL that is true for the row numbers of patients that the caller may reach.
// arg adds an argument to the query and returns its name. $1 must be the tenant.
func (a *access) reaches(patient string, arg func(any) string) string {
	if a.many {
		sql := "EXISTS (SELECT 1 FROM access_patient a WHERE a.tenant_id = $1 AND a.user_id = " + arg(a.user) + " AND a.patient_rid = " + patient + ")"
		if len(a.teams) > 0 {
			sql = "(" + sql + " OR " + inTeams(patient, arg(a.teamIDs())+"::int[]") + ")"
		}
		if len(a.emergencyRows) > 0 {
			sql = "(" + sql + " OR " + patient + " = ANY(" + arg(a.emergencyRows) + "::bigint[]))"
		}
		return sql
	}
	return patient + " = ANY(" + arg(a.patients) + "::bigint[])"
}

// onlyPatients returns a condition on rows r of resource that are patients, or nothing if there is no limit.
func (a *access) onlyPatients(arg func(any) string) string {
	if a.all {
		return ""
	}
	return " AND " + a.reaches("r.rid", arg)
}

// owns returns SQL that is true for records that belong to the caller's patients and to nobody
// else. A record of no patient at all gives NULL, which becomes false.
func (a *access) owns(rid string, arg func(any) string) string {
	return "COALESCE((SELECT bool_and(" + a.reaches("c.patient_rid", arg) + ") FROM resource_compartment c WHERE c.tenant_id = $1 AND c.rid = " + rid + "), false)"
}

// ownsVersion is like owns, for a row of resource_version.
func (a *access) ownsVersion(alias string, arg func(any) string) string {
	return "COALESCE((SELECT bool_and(" + a.reaches("p", arg) + ") FROM unnest(" + alias + ".patients) p), false)"
}

// limited reports whether access to a type of record depends on whose it is.
func (a *access) limited(resourceType string) bool {
	return !a.all && !slices.Contains(shared, resourceType)
}

// current returns a condition on one row r of resource, which may be deleted, or nothing if there
// is no limit. A deleted record has left resource_compartment, so this looks at its last version.
func (a *access) current(resourceType string, arg func(any) string) string {
	if !a.limited(resourceType) {
		return ""
	}
	return " AND EXISTS (SELECT 1 FROM resource_version v WHERE v.tenant_id = $1 AND v.rid = r.rid AND v.version_id = r.version_id AND " +
		a.ownsVersion("v", arg) + ")"
}

// adder returns a function that adds an argument to args and returns its name.
func adder(args *[]any) func(any) string {
	return func(v any) string {
		*args = append(*args, v)
		return fmt.Sprintf("$%d", len(*args))
	}
}

// find returns the row and version numbers of a record that the caller may see.
func (t *Tx) find(ctx context.Context, resourceType, id string) (rid, version int64, err error) {
	args := []any{t.tenant, resourceType, id}
	err = t.tx.QueryRow(ctx, `SELECT r.rid, r.version_id FROM resource r WHERE r.tenant_id = $1 AND r.res_type = $2 AND r.id = $3`+
		t.access.current(resourceType, adder(&args)), args...).Scan(&rid, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		err = t.missing(ctx, resourceType, id)
	}
	return rid, version, err
}

// missing returns the reason that a record was not found: ErrNotFound or ErrHidden.
func (t *Tx) missing(ctx context.Context, resourceType, id string) error {
	if !t.access.limited(resourceType) {
		return ErrNotFound
	}
	var exists bool
	err := t.tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM resource WHERE tenant_id = $1 AND res_type = $2 AND id = $3)`,
		t.tenant, resourceType, id).Scan(&exists)
	if err == nil && exists {
		return ErrHidden
	} else if err == nil {
		return ErrNotFound
	}
	return err
}

// mayWrite refuses types that a limited caller can never save. It must come before anything that
// depends on whether a record exists.
func (t *Tx) mayWrite(resourceType string) error {
	if !t.access.all && (slices.Contains(shared, resourceType) || !search.BelongsToPatients(resourceType)) {
		return ErrNotAllowed
	}
	return nil
}

// maySave refuses a record that would belong to nobody, and so be hidden from the caller who
// saves it. lockPatients has already made sure that the caller reaches every patient it names.
func (t *Tx) maySave(patients []int64) error {
	if !t.access.all && len(patients) == 0 {
		return ErrNotAllowed
	}
	return nil
}
