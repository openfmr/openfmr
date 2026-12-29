package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// KeepAudit sets how many days a tenant keeps its audit records. 0 keeps them for ever.
// The connection must be the owner role. Nothing is deleted before [CleanAudit] runs.
func KeepAudit(ctx context.Context, conn *pgx.Conn, slug string, days int) error {
	if err := checkAuditDays(days); err != nil {
		return err
	}
	return asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		if _, err := tx.Exec(ctx, `UPDATE tenant SET audit_days = nullif($2::int, 0) WHERE tenant_id = $1`, tenant, days); err != nil {
			return err
		}
		return commandAudit(ctx, tx, tenant, "audit-keep", fmt.Sprintf("days=%d", days))
	})
}

func checkAuditDays(days int) error {
	if days < 0 || days > 100_000 {
		return refuse("the number of days must be between 0 and 100000")
	}
	return nil
}

// CleanedAudit says how many audit records of a tenant [CleanAudit] deleted.
type CleanedAudit struct {
	Slug    string
	Deleted int64
}

// auditBatch keeps each transaction short, so that the server can go on working.
var auditBatch = 5000

// CleanAudit deletes the audit records that are older than their tenant keeps them, and saves
// in the audit how many. It can be stopped and run again. The connection must be the owner role.
func CleanAudit(ctx context.Context, conn *pgx.Conn) ([]CleanedAudit, error) {
	rows, err := conn.Query(ctx, `SELECT slug, now() - make_interval(days => audit_days) FROM tenant WHERE audit_days IS NOT NULL ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	type due struct {
		Slug   string
		Before time.Time
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[due])
	if err != nil {
		return nil, err
	}
	var done []CleanedAudit
	for _, d := range list {
		c := CleanedAudit{Slug: d.Slug}
		for more := true; more; {
			err := asTenant(ctx, conn, d.Slug, func(tx pgx.Tx, tenant int) error {
				var n int64
				err := tx.QueryRow(ctx, `
					WITH old AS MATERIALIZED (
						SELECT occurred_at, audit_id FROM audit_event WHERE tenant_id = $1 AND occurred_at < $2 ORDER BY occurred_at, audit_id LIMIT $3
					), patients AS (
						DELETE FROM audit_patient p USING old WHERE p.tenant_id = $1 AND p.occurred_at = old.occurred_at AND p.audit_id = old.audit_id
					), events AS (
						DELETE FROM audit_event e USING old WHERE e.tenant_id = $1 AND e.occurred_at = old.occurred_at AND e.audit_id = old.audit_id RETURNING 1
					) SELECT count(*) FROM events`, tenant, d.Before, auditBatch).Scan(&n)
				if err != nil {
					return err
				}
				more = n == int64(auditBatch)
				if !more { // they are part of the audit
					if _, err := tx.Exec(ctx, `DELETE FROM access_emergency WHERE tenant_id = $1 AND ends_at < $2`, tenant, d.Before); err != nil {
						return err
					}
				}
				if n == 0 {
					return nil
				}
				c.Deleted += n
				return commandAudit(ctx, tx, tenant, "audit-clean", fmt.Sprintf("deleted=%d before=%s", n, d.Before.UTC().Format(time.RFC3339)))
			})
			if err != nil {
				return done, fmt.Errorf("tenant %s: %w", d.Slug, err)
			}
		}
		done = append(done, c)
	}
	return done, nil
}
