package store

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// The server's side of notifications: what is waiting, and what became of it.
// The management functions are in webhook_admin.go.

const (
	webhookBatch = 100
	// webhookLease is how long nobody else sends what somebody has taken. It is far longer than
	// one attempt, and matters only if the server stops in the middle.
	webhookLease = 2 * time.Minute
	// webhookPatience is how long a change is tried, and webhookKept how long after the change it is
	// forgotten if that did not work.
	webhookPatience, webhookKept = 3 * 24 * time.Hour, 30 * 24 * time.Hour
)

// Delivery is a message to one webhook, about up to 100 changes.
type Delivery struct {
	Webhook, URL string
	Secret       []byte
	Changes      []Change

	webhook int
	ids     []int64
}

// Change says that a record changed. It never has the record itself.
type Change struct {
	Type, ID string
	Version  int64
	Method   string // the HTTP method that made this version
	Time     time.Time
}

// Changed gets a value when a change was saved that a webhook must be told about. It only knows of
// changes made through this Store. Others are found by looking from time to time.
func (s *Store) Changed() <-chan struct{} { return s.changed }

// NotifyingTenants returns the active tenants that have webhooks.
func (s *Store) NotifyingTenants(ctx context.Context) ([]Tenant, error) {
	rows, err := s.pool.Query(ctx, `SELECT tenant_id, slug FROM tenant WHERE notifies AND status = 'active' ORDER BY tenant_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (t Tenant, err error) { return t, row.Scan(&t.id, &t.Slug) })
}

// TakeDeliveries returns the next message for each webhook of a tenant that has one waiting.
// It is the caller's for a while, and must then be given to [Store.Delivered] or [Store.NotDelivered].
func (s *Store) TakeDeliveries(ctx context.Context, t Tenant) (list []Delivery, err error) {
	err = s.InTenant(ctx, t, Caller{AllPatients: true}, func(tx *Tx) error {
		if _, err := tx.tx.Exec(ctx, `DELETE FROM webhook_delivery WHERE tenant_id = $1 AND due_at = 'infinity' AND changed_at < now() - $2::interval`, t.id, webhookKept); err != nil {
			return err
		}
		rows, err := tx.tx.Query(ctx, `SELECT webhook_id, name, url, secret FROM webhook w WHERE tenant_id = $1 AND active
			AND EXISTS (SELECT 1 FROM webhook_delivery d WHERE d.tenant_id = $1 AND d.webhook_id = w.webhook_id AND d.due_at <= now()) ORDER BY webhook_id`, t.id)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (d Delivery, err error) {
			return d, row.Scan(&d.webhook, &d.Webhook, &d.URL, &d.Secret)
		})
		if err != nil {
			return err
		}
		for i := range list {
			d := &list[i]
			rows, err := tx.tx.Query(ctx, `
				WITH next AS (
					SELECT delivery_id FROM webhook_delivery WHERE tenant_id = $1 AND webhook_id = $2 AND due_at <= now()
					ORDER BY due_at, delivery_id LIMIT $3 FOR UPDATE SKIP LOCKED
				), taken AS (
					UPDATE webhook_delivery d SET due_at = now() + $4::interval, attempts = attempts + 1 FROM next
					WHERE d.tenant_id = $1 AND d.delivery_id = next.delivery_id
					RETURNING d.delivery_id, res_type, res_id, version_id, method, changed_at
				) SELECT * FROM taken ORDER BY delivery_id`, t.id, d.webhook, webhookBatch, webhookLease)
			if err != nil {
				return err
			}
			var id int64
			var c Change
			_, err = pgx.ForEachRow(rows, []any{&id, &c.Type, &c.ID, &c.Version, &c.Method, &c.Time}, func() error {
				d.ids, d.Changes = append(d.ids, id), append(d.Changes, c)
				return nil
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	return slices.DeleteFunc(list, func(d Delivery) bool { return len(d.ids) == 0 }), err // another server took them
}

// Delivered forgets a message that arrived. The audit says who was told about which patients.
func (s *Store) Delivered(ctx context.Context, t Tenant, d Delivery) error {
	return s.InTenant(ctx, t, Caller{AllPatients: true}, func(tx *Tx) error {
		if _, err := tx.tx.Exec(ctx, `DELETE FROM webhook_delivery WHERE tenant_id = $1 AND delivery_id = ANY($2)`, t.id, d.ids); err != nil {
			return err
		}
		var patients []string
		for _, c := range d.Changes {
			if c.Type == "Patient" {
				patients = append(patients, c.ID)
			}
		}
		return tx.Audit(ctx, AuditEntry{RequestID: NewID(), Issuer: "openfmr", Subject: "webhook " + d.Webhook, Action: "notify", Outcome: "success", Patients: patients})
	})
}

// NotDelivered keeps a message for another attempt: after 10 seconds, then after twice as long each
// time, up to an hour. After three days it gives up, until somebody asks to try again.
func (s *Store) NotDelivered(ctx context.Context, t Tenant, d Delivery, reason string) error {
	return s.InTenant(ctx, t, Caller{AllPatients: true}, func(tx *Tx) error {
		_, err := tx.tx.Exec(ctx, `UPDATE webhook_delivery SET error = $3, due_at = CASE
				WHEN changed_at < now() - $4::interval AND attempts > 1 THEN 'infinity'
				ELSE now() + least(interval '1 hour', interval '10 seconds' * 2 ^ least(attempts - 1, 10)) END
			WHERE tenant_id = $1 AND delivery_id = ANY($2)`, t.id, d.ids, reason, webhookPatience)
		return err
	})
}
