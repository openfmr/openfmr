package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/database"
)

// EmergencyInfo describes one use of emergency access.
type EmergencyInfo struct {
	ID, Issuer, User, ClientID string
	Patient, Reason            string
	Started, Ends              time.Time
	Reviewed                   *time.Time // nil if nobody has looked at it
	ReviewedBy, Note           string
}

const emergencyInfo = `SELECT e.emergency_id::text, e.issuer, e.subject, e.client_id, r.id, e.reason, e.started_at, e.ends_at, e.reviewed_at, e.reviewed_by, e.note
	FROM access_emergency e JOIN resource r ON r.tenant_id = $1 AND r.rid = e.patient_rid WHERE e.tenant_id = $1 `

// ListEmergencies returns those that nobody has reviewed, or all, oldest first. after is the ID of the
// last one of the page before. This is audited, because it names patients.
func ListEmergencies(ctx context.Context, conn *pgx.Conn, slug string, all bool, after string, limit int) (list []EmergencyInfo, err error) {
	err = asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		if after != "" {
			if err := findEmergency(ctx, tx, tenant, after); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, emergencyInfo+`AND ($2 OR e.reviewed_at IS NULL) AND ($3 = '' OR (e.started_at, e.emergency_id::text) >
			(SELECT started_at, emergency_id::text FROM access_emergency WHERE tenant_id = $1 AND emergency_id::text = $3))
			ORDER BY e.started_at, e.emergency_id::text LIMIT $4`, tenant, all, after, limit)
		if err != nil {
			return err
		}
		if list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[EmergencyInfo]); err != nil {
			return err
		}
		var patients []string
		for _, e := range list {
			patients = append(patients, e.Patient)
		}
		return commandAudit(ctx, tx, tenant, "emergency-list", "", patients...)
	})
	return list, err
}

func findEmergency(ctx context.Context, tx pgx.Tx, tenant int, id string) error {
	var found bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM access_emergency WHERE tenant_id = $1 AND emergency_id::text = $2)`, tenant, id).Scan(&found)
	if err == nil && !found {
		err = &database.Refusal{Message: "there is no such emergency access", Missing: true}
	}
	return err
}

// EmergencyChange is what an administrator does about a use of emergency access.
type EmergencyChange struct {
	End    bool    // at once
	Review *string // it has been looked at, with a note that may be empty
}

// ChangeEmergency ends or reviews a use of emergency access.
func ChangeEmergency(ctx context.Context, conn *pgx.Conn, slug, id string, c EmergencyChange) error {
	if !c.End && c.Review == nil {
		return refuse("say whether to end it or that it was reviewed")
	}
	if c.Review != nil && !ReadableText(*c.Review, 500) {
		return refuse("a note has at most 500 characters")
	}
	return asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		by := "command line"
		if a, ok := ctx.Value(actorKey{}).(Actor); ok {
			by = a.Subject
		}
		var patient string
		err := tx.QueryRow(ctx, `UPDATE access_emergency e SET ends_at = CASE WHEN $3 THEN least(ends_at, now()) ELSE ends_at END,
				reviewed_at = CASE WHEN $4::text IS NULL THEN reviewed_at ELSE now() END, reviewed_by = CASE WHEN $4::text IS NULL THEN reviewed_by ELSE $5 END, note = coalesce($4, note)
			FROM resource r WHERE e.tenant_id = $1 AND e.emergency_id::text = $2 AND r.tenant_id = $1 AND r.rid = e.patient_rid RETURNING r.id`,
			tenant, id, c.End, c.Review, by).Scan(&patient)
		if errors.Is(err, pgx.ErrNoRows) {
			return findEmergency(ctx, tx, tenant, id)
		} else if err != nil {
			return err
		}
		for action, done := range map[string]bool{"emergency-end": c.End, "emergency-review": c.Review != nil} {
			if done {
				if err := commandAudit(ctx, tx, tenant, action, "emergency="+id, patient); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
