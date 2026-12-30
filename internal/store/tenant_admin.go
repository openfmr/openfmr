package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/database"
)

// Managing tenants and their login servers. Like all management functions, these need a connection
// as the owner role, and save an audit record together with the change.

func refuse(format string, args ...any) error {
	return &database.Refusal{Message: fmt.Sprintf(format, args...)}
}

// Actor is who uses the management functions. Without one, it is the command line.
type Actor struct {
	RequestID, Issuer, Subject, ClientID string
	SourceIP                             netip.Addr
}

type actorKey struct{}

// WithActor makes the audit records of management functions name a.
func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

func commandAudit(ctx context.Context, tx pgx.Tx, tenant int, action, query string, patients ...string) error {
	a, ok := ctx.Value(actorKey{}).(Actor)
	if !ok {
		a = Actor{RequestID: rand.Text(), Issuer: "openfmr", Subject: "command line"}
	}
	t := &Tx{tx: tx, tenant: tenant}
	return t.Audit(ctx, AuditEntry{
		RequestID: a.RequestID, Issuer: a.Issuer, Subject: a.Subject, ClientID: a.ClientID, SourceIP: a.SourceIP,
		Action: action, Outcome: "success", Query: query, Patients: patients,
	})
}

// TenantInfo describes a tenant.
type TenantInfo struct {
	Slug, Name, Timezone string
	Suspended            bool // nobody can use it
	RefuseProfileErrors  bool
	AuditDays            int      // 0 means for ever
	Follows              []string // definitions of a server that it says it follows, for /metadata
	PublicMetadata       bool     // /metadata shows them and its packages without a token
	Created              time.Time
}

const tenantInfo = `SELECT slug, name, timezone, status = 'suspended', refuse_profile_errors, coalesce(audit_days, 0), follows, public_metadata, created_at FROM tenant `

// CreateTenant adds a tenant with a slug, a name and a time zone. The zone can't be changed later,
// because dates that are already saved were understood with it.
func CreateTenant(ctx context.Context, conn *pgx.Conn, t TenantInfo) error {
	zone := cmp.Or(t.Timezone, "UTC")
	if _, err := time.LoadLocation(zone); err != nil || zone == "Local" {
		return refuse("%q is not a time zone; use a name such as Asia/Kathmandu", zone)
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := database.CreateTenant(ctx, tx, t.Slug, t.Name); err != nil {
			return err
		}
		return asTenantIn(ctx, tx, t.Slug, func(tx pgx.Tx, tenant int) error {
			if _, err := tx.Exec(ctx, `UPDATE tenant SET timezone = $2 WHERE tenant_id = $1`, tenant, zone); err != nil {
				return err
			}
			return commandAudit(ctx, tx, tenant, "tenant-create", "")
		})
	})
}

// ListTenants returns every tenant.
func ListTenants(ctx context.Context, conn *pgx.Conn) ([]TenantInfo, error) {
	rows, err := conn.Query(ctx, tenantInfo+`ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[TenantInfo])
}

// ShowTenant returns one tenant.
func ShowTenant(ctx context.Context, conn *pgx.Conn, slug string) (t TenantInfo, err error) {
	err = asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		rows, err := tx.Query(ctx, tenantInfo+`WHERE tenant_id = $1`, tenant)
		if err != nil {
			return err
		}
		t, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[TenantInfo])
		return err
	})
	return t, err
}

// TenantChange has the settings to change. nil leaves one as it is.
type TenantChange struct {
	Name                *string
	Suspended           *bool
	RefuseProfileErrors *bool
	AuditDays           *int
	Follows             *[]string // all of them; an empty list removes them
	PublicMetadata      *bool
}

// ChangeTenant changes the settings of a tenant, all or none. A suspended tenant refuses every
// request from the next one on, and loses nothing.
func ChangeTenant(ctx context.Context, conn *pgx.Conn, slug string, c TenantChange) error {
	if c.Name != nil && strings.TrimSpace(*c.Name) == "" {
		return refuse("a tenant needs a name")
	}
	if c.AuditDays != nil {
		if err := checkAuditDays(*c.AuditDays); err != nil {
			return err
		}
	}
	if c.Follows != nil {
		if err := checkFollows(*c.Follows); err != nil {
			return err
		}
	}
	return asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		_, err := tx.Exec(ctx, `UPDATE tenant SET name = coalesce($2, name),
				status = CASE $3::boolean WHEN true THEN 'suspended' WHEN false THEN 'active' ELSE status END,
				refuse_profile_errors = coalesce($4, refuse_profile_errors),
				audit_days = CASE WHEN $5::int IS NULL THEN audit_days ELSE nullif($5, 0) END,
				follows = coalesce($6, follows),
				public_metadata = coalesce($7, public_metadata)
			WHERE tenant_id = $1`, tenant, c.Name, c.Suspended, c.RefuseProfileErrors, c.AuditDays, c.Follows, c.PublicMetadata)
		if err != nil {
			return err
		}
		var changes []string
		if c.Name != nil {
			changes = append(changes, "name")
		}
		if c.Suspended != nil {
			changes = append(changes, fmt.Sprint("suspended=", *c.Suspended))
		}
		if c.RefuseProfileErrors != nil {
			changes = append(changes, fmt.Sprint("refuse=", *c.RefuseProfileErrors))
		}
		if c.AuditDays != nil {
			changes = append(changes, fmt.Sprint("days=", *c.AuditDays))
		}
		if c.Follows != nil {
			changes = append(changes, "follows="+strings.Join(*c.Follows, ","))
		}
		if c.PublicMetadata != nil {
			changes = append(changes, fmt.Sprint("public-metadata=", *c.PublicMetadata))
		}
		return commandAudit(ctx, tx, tenant, "tenant-change", strings.Join(changes, " "))
	})
}

// checkFollows makes sure that these are addresses of definitions, such as
// http://example.org/CapabilityStatement/server or the same with |1.0 for one version.
func checkFollows(list []string) error {
	if len(list) > 10 {
		return refuse("a tenant can follow at most 10 definitions")
	}
	for i, one := range list {
		address, version, versioned := strings.Cut(one, "|")
		u, err := url.Parse(address)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" ||
			len(one) > 300 || strings.ContainsFunc(one, func(r rune) bool { return r <= ' ' || r == ',' || r > '~' }) ||
			versioned && (version == "" || strings.Contains(version, "|")) {
			return refuse("%q is not the address of a definition; use one such as http://example.org/CapabilityStatement/server", one)
		}
		if slices.Contains(list[:i], one) {
			return refuse("%q is there twice", one)
		}
	}
	return nil
}

// IssuerInfo is a login server of a tenant. Users is "listed" or "all".
type IssuerInfo struct {
	Issuer, Audience, Users, PatientClaim string
	TeamClaim                             *string // empty: no claim names teams
}

// SetIssuer adds a login server to a tenant, or changes it. Empty Users and PatientClaim,
// and a TeamClaim of nil, keep what is there.
func SetIssuer(ctx context.Context, conn *pgx.Conn, slug string, i IssuerInfo) error {
	return asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		if err := database.AddIssuer(ctx, tx, slug, i.Issuer, i.Audience); err != nil {
			return err
		}
		if err := database.SetIssuerAccess(ctx, tx, slug, i.Issuer, i.Users, i.PatientClaim); err != nil {
			return err
		}
		change := fmt.Sprintf("issuer=%s audience=%s users=%s claim=%s", i.Issuer, i.Audience, i.Users, i.PatientClaim)
		if i.TeamClaim != nil {
			if _, err := tx.Exec(ctx, `UPDATE tenant_issuer SET team_claim = $3 WHERE tenant_id = $1 AND issuer = $2`, tenant, i.Issuer, *i.TeamClaim); err != nil {
				return err
			}
			change += " teams=" + *i.TeamClaim
		}
		return commandAudit(ctx, tx, tenant, "issuer-set", change)
	})
}

// ListIssuers returns the login servers of a tenant.
func ListIssuers(ctx context.Context, conn *pgx.Conn, slug string) (list []IssuerInfo, err error) {
	err = asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		rows, err := tx.Query(ctx, `SELECT issuer, audience, CASE WHEN all_patients THEN 'all' ELSE 'listed' END, patient_claim, team_claim
			FROM tenant_issuer WHERE tenant_id = $1 ORDER BY issuer`, tenant)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[IssuerInfo])
		return err
	})
	return list, err
}

// AccessUser is a user or app that the tenant has an entry for.
type AccessUser struct {
	Issuer, Subject string
	AllPatients     bool
	Patients        int // how many are on the list
}

// ListAccess returns up to limit entries after the given one, in order.
func ListAccess(ctx context.Context, conn *pgx.Conn, slug string, after AccessUser, limit int) (list []AccessUser, err error) {
	err = asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		rows, err := tx.Query(ctx, `SELECT issuer, subject, all_patients,
				(SELECT count(*) FROM access_patient p WHERE p.tenant_id = $1 AND p.user_id = u.user_id)
			FROM access_user u WHERE tenant_id = $1 AND (issuer COLLATE "C", subject) > ($2, $3)
			ORDER BY issuer COLLATE "C", subject LIMIT $4`, tenant, after.Issuer, after.Subject, limit)
		if err != nil {
			return err
		}
		if list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[AccessUser]); err != nil {
			return err
		}
		return commandAudit(ctx, tx, tenant, "access-list", "")
	})
	return list, err
}

// ReadAccess is [ShowAccess] for somebody else than the operator of the server, so it is audited.
func ReadAccess(ctx context.Context, conn *pgx.Conn, k AccessKey) (rule AccessRule, err error) {
	if rule, err = ShowAccess(ctx, conn, k); errors.Is(err, ErrNotFound) {
		return rule, &database.Refusal{Message: "the tenant has no entry for this user; the setting of the login server decides", Missing: true}
	} else if err != nil {
		return rule, err
	}
	return rule, asTenant(ctx, conn, k.Tenant, func(tx pgx.Tx, tenant int) error {
		return commandAudit(ctx, tx, tenant, "access-show", k.query(), rule.Patients...)
	})
}

// asTenantIn runs fn for the tenant with this slug, in a transaction that has begun.
func asTenantIn(ctx context.Context, tx pgx.Tx, slug string, fn func(tx pgx.Tx, tenant int) error) error {
	var tenant int
	err := tx.QueryRow(ctx, `SELECT tenant_id FROM tenant WHERE slug = $1`, slug).Scan(&tenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return &database.Refusal{Message: fmt.Sprintf("there is no tenant called %q", slug), Missing: true}
	} else if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1::int::text, true)`, tenant); err != nil {
		return err
	}
	return fn(tx, tenant)
}
