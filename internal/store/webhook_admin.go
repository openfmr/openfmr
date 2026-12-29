package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/fhir"
)

// WebhookInfo is an address that is told about changes.
type WebhookInfo struct {
	Name, URL string
	Types     []string // empty means every type
	Active    bool
	Created   time.Time

	Waiting   int    // changes that it was not told about yet
	Failed    int    // changes that the server gave up on
	LastError string // of what is still waiting or failed
}

var webhookName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

const maxWebhooks = 20

func checkTypes(types []string) error {
	for _, typ := range types {
		if !fhir.IsType(typ) {
			return refuse("%q is not a FHIR type", typ)
		}
	}
	return nil
}

// ListWebhooks returns the webhooks of a tenant. It does not return their secrets.
func ListWebhooks(ctx context.Context, conn *pgx.Conn, slug string) (list []WebhookInfo, err error) {
	err = asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		rows, err := tx.Query(ctx, `
			SELECT name, url, types, active, created_at, coalesce(d.waiting, 0), coalesce(d.failed, 0), coalesce(d.error, '')
			FROM webhook w LEFT JOIN (
				SELECT webhook_id, count(*) FILTER (WHERE due_at < 'infinity') AS waiting, count(*) FILTER (WHERE due_at = 'infinity') AS failed,
					(array_agg(error ORDER BY delivery_id DESC) FILTER (WHERE error IS NOT NULL))[1] AS error
				FROM webhook_delivery WHERE tenant_id = $1 GROUP BY 1
			) d USING (webhook_id) WHERE tenant_id = $1 ORDER BY name`, tenant)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[WebhookInfo])
		return err
	})
	return list, err
}

// CreateWebhook adds a webhook and returns its secret, which is not shown again. The caller must have
// checked the address.
func CreateWebhook(ctx context.Context, conn *pgx.Conn, slug string, w WebhookInfo) (secret []byte, err error) {
	if !webhookName.MatchString(w.Name) {
		return nil, refuse("a name has 1 to 63 characters: lower-case letters, digits and hyphens")
	}
	if err := checkTypes(w.Types); err != nil {
		return nil, err
	}
	secret = make([]byte, 32)
	rand.Read(secret)
	return secret, asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		// The lock keeps two requests from passing the limit together.
		if _, err := tx.Exec(ctx, `UPDATE tenant SET notifies = true WHERE tenant_id = $1`, tenant); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM webhook WHERE tenant_id = $1`, tenant).Scan(&n); err != nil {
			return err
		}
		if n >= maxWebhooks {
			return refuse("a tenant can have at most %d webhooks", maxWebhooks)
		}
		_, err := tx.Exec(ctx, `INSERT INTO webhook (tenant_id, name, url, types, secret) VALUES ($1, $2, $3, $4, $5)`,
			tenant, w.Name, w.URL, orEmpty(w.Types), secret)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return &database.Refusal{Message: fmt.Sprintf("there is a webhook called %q already", w.Name), Exists: true}
		} else if err != nil {
			return err
		}
		return commandAudit(ctx, tx, tenant, "webhook-create", w.query())
	})
}

func (w WebhookInfo) query() string {
	return "webhook=" + w.Name + " url=" + w.URL + " types=" + strings.Join(w.Types, ",")
}

// WebhookChange has what to change. nil leaves it as it is.
type WebhookChange struct {
	URL    *string
	Types  *[]string
	Active *bool
}

// ChangeWebhook changes a webhook. While it is not active, it misses changes and keeps what was waiting.
func ChangeWebhook(ctx context.Context, conn *pgx.Conn, slug, name string, c WebhookChange) error {
	var types []string
	if c.Types != nil {
		types = orEmpty(slices.Clone(*c.Types))
		if err := checkTypes(types); err != nil {
			return err
		}
	}
	return changeWebhook(ctx, conn, slug, name, func(tx pgx.Tx, tenant int) (string, error) {
		w := WebhookInfo{Name: name}
		err := tx.QueryRow(ctx, `UPDATE webhook SET url = coalesce($3, url), types = coalesce($4, types), active = coalesce($5, active)
			WHERE tenant_id = $1 AND name = $2 RETURNING url, types, active`, tenant, name, c.URL, types, c.Active).Scan(&w.URL, &w.Types, &w.Active)
		return "webhook-change " + w.query() + fmt.Sprint(" active=", w.Active), err
	})
}

// DeleteWebhook removes a webhook and all that it was not told about yet.
func DeleteWebhook(ctx context.Context, conn *pgx.Conn, slug, name string) error {
	return changeWebhook(ctx, conn, slug, name, func(tx pgx.Tx, tenant int) (string, error) {
		var id int
		err := tx.QueryRow(ctx, `DELETE FROM webhook WHERE tenant_id = $1 AND name = $2 RETURNING webhook_id`, tenant, name).Scan(&id)
		if err == nil {
			_, err = tx.Exec(ctx, `UPDATE tenant SET notifies = EXISTS (SELECT 1 FROM webhook WHERE tenant_id = $1) WHERE tenant_id = $1`, tenant)
		}
		return "webhook-delete webhook=" + name, err
	})
}

// RetryWebhook makes the server send at once everything that waits or failed.
func RetryWebhook(ctx context.Context, conn *pgx.Conn, slug, name string) error {
	return changeWebhook(ctx, conn, slug, name, func(tx pgx.Tx, tenant int) (string, error) {
		var id int
		err := tx.QueryRow(ctx, `SELECT webhook_id FROM webhook WHERE tenant_id = $1 AND name = $2`, tenant, name).Scan(&id)
		if err == nil {
			_, err = tx.Exec(ctx, `UPDATE webhook_delivery SET due_at = now(), attempts = 0 WHERE tenant_id = $1 AND webhook_id = $2 AND error IS NOT NULL`, tenant, id)
		}
		return "webhook-retry webhook=" + name, err
	})
}

// changeWebhook runs fn, which returns the action and what to save with it in the audit.
func changeWebhook(ctx context.Context, conn *pgx.Conn, slug, name string, fn func(tx pgx.Tx, tenant int) (string, error)) error {
	return asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		// The same lock as in CreateWebhook, so that notifies is always right.
		if _, err := tx.Exec(ctx, `SELECT FROM tenant WHERE tenant_id = $1 FOR UPDATE`, tenant); err != nil {
			return err
		}
		did, err := fn(tx, tenant)
		if errors.Is(err, pgx.ErrNoRows) {
			return &database.Refusal{Message: fmt.Sprintf("there is no webhook called %q", name), Missing: true}
		} else if err != nil {
			return err
		}
		action, query, _ := strings.Cut(did, " ")
		return commandAudit(ctx, tx, tenant, action, query)
	})
}
