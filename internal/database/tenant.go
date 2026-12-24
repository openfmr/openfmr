package database

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

// CreateTenant adds a tenant. The slug becomes part of its web address.
func CreateTenant(ctx context.Context, conn *pgx.Conn, slug, name string) error {
	if !slugPattern.MatchString(slug) {
		return errors.New("a tenant slug has 2 to 63 characters: lower-case letters, digits and hyphens")
	}
	if name == "" {
		return errors.New("a tenant needs a name")
	}
	_, err := conn.Exec(ctx, `INSERT INTO tenant (slug, name) VALUES ($1, $2)`, slug, name)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return fmt.Errorf("a tenant called %q already exists", slug)
	}
	return err
}

// AddIssuer lets tokens from one login server reach one tenant.
// Adding an issuer again changes its audience.
func AddIssuer(ctx context.Context, conn *pgx.Conn, slug, issuer, audience string) error {
	if err := checkIssuer(issuer); err != nil {
		return err
	}
	if audience == "" {
		return errors.New("an issuer needs an audience, so that tokens made for other programs are refused")
	}
	tag, err := conn.Exec(ctx, `
		INSERT INTO tenant_issuer (tenant_id, issuer, audience)
		SELECT tenant_id, $2, $3 FROM tenant WHERE slug = $1
		ON CONFLICT (tenant_id, issuer) DO UPDATE SET audience = excluded.audience`, slug, issuer, audience)
	if err == nil && tag.RowsAffected() == 0 {
		return fmt.Errorf("there is no tenant called %q", slug)
	}
	return err
}

// checkIssuer requires HTTPS, because the server downloads the token signing keys from
// this address. Plain HTTP is only allowed on this computer, for development.
func checkIssuer(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%q is not a valid issuer address", issuer)
	}
	ip := net.ParseIP(u.Hostname())
	local := u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return fmt.Errorf("issuer %q must use https", issuer)
	}
	return nil
}
