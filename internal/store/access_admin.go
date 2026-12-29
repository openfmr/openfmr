package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// AccessRule is what a tenant allows one user or app to reach.
type AccessRule struct {
	AllPatients bool
	Patients    []string // ids
}

// AccessKey names a user or app: the login server, and the "sub" claim in its tokens.
type AccessKey struct{ Tenant, Issuer, Subject string }

// SetAccess replaces what a user or app may reach. Like the other functions here, it needs
// a connection as the owner role, and saves an audit record together with the change.
func SetAccess(ctx context.Context, conn *pgx.Conn, k AccessKey, rule AccessRule) error {
	if rule.AllPatients && len(rule.Patients) > 0 {
		return errors.New("choose either all patients or a list")
	}
	return changeAccess(ctx, conn, k, "access-set", rule.Patients, func(tx pgx.Tx, tenant int) error {
		user, _, err := accessUser(ctx, tx, tenant, k, rule.AllPatients)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE access_user SET all_patients = $3 WHERE tenant_id = $1 AND user_id = $2`, tenant, user, rule.AllPatients); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM access_patient WHERE tenant_id = $1 AND user_id = $2`, tenant, user); err != nil {
			return err
		}
		return addAccess(ctx, tx, tenant, user, rule.Patients)
	})
}

// AddAccess adds patients to a list, and makes the list if the user has none.
func AddAccess(ctx context.Context, conn *pgx.Conn, k AccessKey, patients []string) error {
	return changeAccess(ctx, conn, k, "access-add", patients, func(tx pgx.Tx, tenant int) error {
		user, all, err := accessUser(ctx, tx, tenant, k, false)
		if err != nil {
			return err
		}
		if all {
			return errAllPatients
		}
		return addAccess(ctx, tx, tenant, user, patients)
	})
}

// RemoveAccess takes patients off a list. A user whose list is empty reaches no patients.
func RemoveAccess(ctx context.Context, conn *pgx.Conn, k AccessKey, patients []string) error {
	return changeAccess(ctx, conn, k, "access-remove", patients, func(tx pgx.Tx, tenant int) error {
		var user int
		var all bool
		err := tx.QueryRow(ctx, findAccessUser, tenant, k.Issuer, k.Subject).Scan(&user, &all)
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("this user has no list")
		} else if err != nil {
			return err
		}
		if all {
			return errAllPatients
		}
		_, err = tx.Exec(ctx, `DELETE FROM access_patient WHERE tenant_id = $1 AND user_id = $2 AND patient_rid IN (
			SELECT rid FROM resource WHERE tenant_id = $1 AND res_type = 'Patient' AND id = ANY($3))`, tenant, user, patients)
		return err
	})
}

var errAllPatients = errors.New("this user may reach every patient; use \"set\" to give them a list")

// ShowAccess returns the rule for a user, or [ErrNotFound] if the tenant has none.
func ShowAccess(ctx context.Context, conn *pgx.Conn, k AccessKey) (rule AccessRule, err error) {
	err = asTenant(ctx, conn, k.Tenant, func(tx pgx.Tx, tenant int) error {
		err := tx.QueryRow(ctx, `SELECT all_patients, ARRAY(SELECT r.id FROM access_patient a JOIN resource r ON r.tenant_id = $1 AND r.rid = a.patient_rid
				WHERE a.tenant_id = $1 AND a.user_id = u.user_id ORDER BY r.id)
			FROM access_user u WHERE tenant_id = $1 AND issuer = $2 AND subject = $3`, tenant, k.Issuer, k.Subject).
			Scan(&rule.AllPatients, &rule.Patients)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return rule, err
}

// asTenant runs fn in a transaction for the tenant with this slug.
func asTenant(ctx context.Context, conn *pgx.Conn, slug string, fn func(tx pgx.Tx, tenant int) error) error {
	return asTenantWith(ctx, conn, pgx.TxOptions{}, slug, fn)
}

func asTenantWith(ctx context.Context, conn *pgx.Conn, options pgx.TxOptions, slug string, fn func(tx pgx.Tx, tenant int) error) error {
	return pgx.BeginTxFunc(ctx, conn, options, func(tx pgx.Tx) error {
		var tenant int
		err := tx.QueryRow(ctx, `SELECT tenant_id FROM tenant WHERE slug = $1`, slug).Scan(&tenant)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("there is no tenant called %q", slug)
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1::int::text, true)`, tenant); err != nil {
			return err
		}
		return fn(tx, tenant)
	})
}

func changeAccess(ctx context.Context, conn *pgx.Conn, k AccessKey, action string, patients []string, fn func(tx pgx.Tx, tenant int) error) error {
	if k.Subject == "" {
		return errors.New("name the user")
	}
	return asTenant(ctx, conn, k.Tenant, func(tx pgx.Tx, tenant int) error {
		if err := fn(tx, tenant); err != nil {
			return err
		}
		t := &Tx{tx: tx, tenant: tenant}
		return t.Audit(ctx, AuditEntry{
			RequestID: rand.Text(), Issuer: "openfmr", Subject: "command line", Action: action, Outcome: "success",
			Query: "user=" + k.Subject + " issuer=" + k.Issuer, Patients: patients,
		})
	})
}

const findAccessUser = `SELECT user_id, all_patients FROM access_user WHERE tenant_id = $1 AND issuer = $2 AND subject = $3 FOR UPDATE`

// accessUser returns the entry for a user, and makes it if there is none.
func accessUser(ctx context.Context, tx pgx.Tx, tenant int, k AccessKey, all bool) (user int, isAll bool, err error) {
	_, err = tx.Exec(ctx, `INSERT INTO access_user (tenant_id, issuer, subject, all_patients) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`,
		tenant, k.Issuer, k.Subject, all)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return 0, false, fmt.Errorf("%q is not a login server of this tenant; add it with \"openfmr tenant add-issuer\"", k.Issuer)
	} else if err != nil {
		return 0, false, err
	}
	err = tx.QueryRow(ctx, findAccessUser, tenant, k.Issuer, k.Subject).Scan(&user, &isAll)
	return user, isAll, err
}

func addAccess(ctx context.Context, tx pgx.Tx, tenant, user int, ids []string) error {
	rows, err := tx.Query(ctx, `SELECT id FROM resource WHERE tenant_id = $1 AND res_type = 'Patient' AND id = ANY($2) AND NOT deleted`, tenant, ids)
	if err != nil {
		return err
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	missing := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return slices.Contains(found, id) })
	if len(missing) > 0 {
		return fmt.Errorf("no such patients: %s", strings.Join(missing, ", "))
	}
	_, err = tx.Exec(ctx, `INSERT INTO access_patient (tenant_id, user_id, patient_rid)
		SELECT $1, $2, rid FROM resource WHERE tenant_id = $1 AND res_type = 'Patient' AND id = ANY($3) ON CONFLICT DO NOTHING`, tenant, user, ids)
	return err
}
