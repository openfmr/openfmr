package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Teams let their members reach the patients of a ward or department. See
// docs/design/0004-access-by-team.md. The rules that depend on them are in access.go.

// team is one of the teams that a caller is in.
type team struct {
	id          int
	name        string
	newPatients bool // members may register patients

	emergencyHours int // how long members reach a patient in an emergency; 0 if they may not
}

// callerTeams finds the teams of the user $2 and $3, and those that their token names in $4.
const callerTeams = `SELECT t.team_id, t.name, t.new_patients, t.emergency_hours FROM access_team t WHERE t.tenant_id = $1 AND (t.name = ANY($4::text[]) OR EXISTS (
	SELECT 1 FROM access_team_user m JOIN access_user u ON u.tenant_id = $1 AND u.user_id = m.user_id
	WHERE m.tenant_id = $1 AND m.team_id = t.team_id AND u.issuer = $2 AND u.subject = $3)) ORDER BY t.name`

// teamPatients returns SQL that lists the row numbers of the patients of some teams, maybe repeated.
//
// This runs before every request of a member, so it must skip the many links that have ended. With
// row-level security, PostgreSQL uses only plain values to search an index, not a calculation. So
// "since" is worked out first, and OFFSET 0 keeps it there.
func teamPatients(teams string) string {
	return `SELECT patient_rid FROM access_team_patient WHERE tenant_id = $1 AND team_id = ANY(` + teams + `)
		UNION ALL SELECT l.patient_rid
			FROM (SELECT team_id, now() - make_interval(days => keep_days) AS since FROM access_team WHERE tenant_id = $1 AND team_id = ANY(` + teams + `) OFFSET 0) t
			JOIN access_team_source s ON s.tenant_id = $1 AND s.team_id = t.team_id
			JOIN access_link l ON l.tenant_id = $1 AND l.kind = s.kind AND l.target = s.target AND l.ended_at > t.since`
}

// inTeams returns SQL that is true if a patient is in one of the teams.
func inTeams(patient, teams string) string {
	return `EXISTS (SELECT 1 FROM access_team_patient a WHERE a.tenant_id = $1 AND a.team_id = ANY(` + teams + `) AND a.patient_rid = ` + patient + `)
		OR EXISTS (SELECT 1 FROM access_link l
			JOIN access_team_source s ON s.tenant_id = $1 AND s.kind = l.kind AND s.target = l.target AND s.team_id = ANY(` + teams + `)
			JOIN access_team t ON t.tenant_id = $1 AND t.team_id = s.team_id
			WHERE l.tenant_id = $1 AND l.patient_rid = ` + patient + ` AND l.ended_at > now() - make_interval(days => t.keep_days))`
}

// mayRegister returns the caller's teams that let their members register patients.
func (a *access) mayRegister() (teams []int) {
	for _, t := range a.teams {
		if t.newPatients {
			teams = append(teams, t.id)
		}
	}
	return teams
}

// joinTeams adds a patient whom the caller has just registered to these teams.
func (t *Tx) joinTeams(ctx context.Context, id string, teams []int) error {
	var rid int64
	err := t.tx.QueryRow(ctx, `SELECT rid FROM resource WHERE tenant_id = $1 AND res_type = 'Patient' AND id = $2`, t.tenant, id).Scan(&rid)
	if err != nil {
		return err
	}
	_, err = t.tx.Exec(ctx, `INSERT INTO access_team_patient (tenant_id, team_id, patient_rid) SELECT $1, unnest($2::int[]), $3`, t.tenant, teams, rid)
	// The rest of a transaction can save records of the new patient.
	t.access.patients = append(t.access.patients, rid)
	return err
}

func hasLinks(resourceType string) bool {
	return resourceType == "Patient" || resourceType == "Encounter" || resourceType == "CareTeam"
}

// queueLinks saves the links of a record. saved is when the record was saved, because an old record
// that is indexed again must not look as if its visit ended today. isNew means that it has none yet.
func (t *Tx) queueLinks(batch *pgx.Batch, rid int64, resourceType string, x *indexer, saved time.Time, isNew bool) {
	if !hasLinks(resourceType) {
		return
	}
	patient := x.patient
	if resourceType == "Patient" {
		patient = &rid
	}
	if patient == nil || x.values.NoTies {
		if !isNew {
			t.queueUnlink(batch, rid)
		}
		return
	}
	if isNew && len(x.values.Ties) == 0 {
		return
	}
	n := len(x.values.Ties)
	kinds, targets, over, ends := make([]string, n), make([]string, n), make([]bool, n), make([]*time.Time, n)
	for i, l := range x.values.Ties {
		kinds[i], targets[i], over[i] = l.Kind, l.Target, l.Over
		if !l.End.IsZero() {
			ends[i] = &l.End
		}
	}
	// A link that the record no longer has, such as to the ward before, has ended now. One of
	// another patient was a mistake. Saving an ended visit again does not make it end later.
	batch.Queue(`
		WITH new AS (
			SELECT kind, target, CASE WHEN over THEN least(ended_at, $7, now()) ELSE coalesce(ended_at, 'infinity') END AS ended_at
			FROM unnest($3::text[], $4::text[], $5::boolean[], $6::timestamptz[]) n(kind, target, over, ended_at)
		), wrong AS (
			DELETE FROM access_link WHERE tenant_id = $1 AND rid = $2 AND patient_rid <> $8
		), gone AS (
			UPDATE access_link l SET ended_at = now() WHERE tenant_id = $1 AND rid = $2 AND patient_rid = $8 AND ended_at > now()
				AND NOT EXISTS (SELECT 1 FROM new WHERE new.kind = l.kind AND new.target = l.target)
		)
		INSERT INTO access_link AS l (tenant_id, rid, patient_rid, kind, target, ended_at) SELECT $1, $2, $8, kind, target, ended_at FROM new
		ON CONFLICT (tenant_id, rid, patient_rid, kind, target) DO UPDATE SET
			ended_at = CASE WHEN excluded.ended_at <= now() THEN least(l.ended_at, excluded.ended_at) ELSE excluded.ended_at END`,
		t.tenant, rid, kinds, targets, over, ends, saved, *patient)
}

// queueUnlink forgets the links of a record that was deleted or never true.
func (t *Tx) queueUnlink(batch *pgx.Batch, rid int64) {
	batch.Queue(`DELETE FROM access_link WHERE tenant_id = $1 AND rid = $2`, t.tenant, rid)
}
