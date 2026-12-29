package database

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"

	"github.com/jackc/pgx/v5/pgconn"
)

// Refusal says why a management command can't be done. Its text is safe to show to whoever asked.
type Refusal struct {
	Message string
	Missing bool // because something that it names does not exist
	Exists  bool // because something exists already
}

func (r *Refusal) Error() string { return r.Message }

func refuse(format string, args ...any) error { return &Refusal{Message: fmt.Sprintf(format, args...)} }

// DB is a connection or a transaction.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

// CreateTenant adds a tenant. The slug becomes part of its web address.
func CreateTenant(ctx context.Context, conn DB, slug, name string) error {
	if !slugPattern.MatchString(slug) {
		return refuse("a tenant slug has 2 to 63 characters: lower-case letters, digits and hyphens")
	}
	if name == "" {
		return refuse("a tenant needs a name")
	}
	_, err := conn.Exec(ctx, `INSERT INTO tenant (slug, name) VALUES ($1, $2)`, slug, name)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return &Refusal{Message: fmt.Sprintf("a tenant called %q already exists", slug), Exists: true}
	}
	return err
}

// AddIssuer lets tokens from one login server reach one tenant.
// Adding an issuer again changes its audience. Users of a new issuer reach no patients
// until the tenant lists some for them, or [SetIssuerAccess] says otherwise.
func AddIssuer(ctx context.Context, conn DB, slug, issuer, audience string) error {
	if err := CheckIssuer(issuer); err != nil {
		return err
	}
	if audience == "" {
		return refuse("an issuer needs an audience, so that tokens made for other programs are refused")
	}
	tag, err := conn.Exec(ctx, `
		INSERT INTO tenant_issuer (tenant_id, issuer, audience)
		SELECT tenant_id, $2, $3 FROM tenant WHERE slug = $1
		ON CONFLICT (tenant_id, issuer) DO UPDATE SET audience = excluded.audience`, slug, issuer, audience)
	if err == nil && tag.RowsAffected() == 0 {
		return &Refusal{Message: fmt.Sprintf("there is no tenant called %q", slug), Missing: true}
	}
	return err
}

// SetIssuerAccess changes what tokens from one login server may reach. users is "listed" or "all",
// and patientClaim names the claim with the patient id for patient/ scopes. Empty text changes nothing.
func SetIssuerAccess(ctx context.Context, conn DB, slug, issuer, users, patientClaim string) error {
	if users != "" && users != "listed" && users != "all" {
		return refuse("users must be listed or all")
	}
	tag, err := conn.Exec(ctx, `
		UPDATE tenant_issuer SET all_patients = CASE WHEN $3 = '' THEN all_patients ELSE $3 = 'all' END,
			patient_claim = coalesce(nullif($4, ''), patient_claim)
		WHERE issuer = $2 AND tenant_id = (SELECT tenant_id FROM tenant WHERE slug = $1)`, slug, issuer, users, patientClaim)
	if err == nil && tag.RowsAffected() == 0 {
		return &Refusal{Message: fmt.Sprintf("tenant %q has no issuer %q", slug, issuer), Missing: true}
	}
	return err
}

// CheckIssuer requires HTTPS, because the server downloads the token signing keys from
// this address. Plain HTTP is only allowed on this computer, for development.
func CheckIssuer(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return refuse("%q is not a valid issuer address", issuer)
	}
	ip := net.ParseIP(u.Hostname())
	local := u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return refuse("issuer %q must use https", issuer)
	}
	return nil
}
