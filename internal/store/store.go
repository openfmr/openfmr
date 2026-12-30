// Package store reads and writes tenant data in PostgreSQL.
//
// Tenant data can only be reached through [Store.InTenant], which needs a [Tenant].
// PostgreSQL row-level security checks the same thing again, in case a query is wrong.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openfmr/openfmr/internal/database"
)

// ErrNotFound means the thing asked for does not exist, or not in this tenant.
var ErrNotFound = errors.New("not found")

// Store is safe to use from many requests at once.
type Store struct {
	pool   *pgxpool.Pool
	codecs *codecs
	params *searchParams

	changed chan struct{}

	definitions *definitionCache
	own         *ownCache
}

// Tenant is a tenant that exists. Its number is private to this package,
// so other code can only get one by looking it up.
type Tenant struct {
	id   int
	Slug string
	Zone *time.Location // for dates that have no time zone

	RefuseProfileErrors bool // do not save a record that breaks a profile it names
	ownSearch           bool // it has search parameters from packages
}

// Open connects as the server role and refuses to continue if that role is unsafe
// or the schema is not the one this program was built for.
func Open(ctx context.Context, url string) (*Store, error) {
	c, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("database URL: %w", err)
	}
	for name, value := range map[string]string{
		// Plan for the actual values. A shared plan would suit either a common code or a rare one, not both.
		"plan_cache_mode":                     "force_custom_plan",
		"statement_timeout":                   "30s",
		"lock_timeout":                        "10s",
		"idle_in_transaction_session_timeout": "60s",
	} {
		c.ConnConfig.RuntimeParams[name] = value
	}
	pool, err := pgxpool.NewWithConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	s := &Store{pool: pool, codecs: &codecs{byID: map[int]*codec{}}, definitions: &definitionCache{}, own: &ownCache{}, changed: make(chan struct{}, 1)}
	if err := s.check(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return s, nil
}

// Close waits for running queries and disconnects.
func (s *Store) Close() { s.pool.Close() }

// Ping reports whether the database answers.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *Store) check(ctx context.Context) error {
	// A superuser, a role with BYPASSRLS, or an owner of the tables could get past row-level security.
	var role string
	var unsafe bool
	err := s.pool.QueryRow(ctx, `
		SELECT current_user, rolsuper OR rolbypassrls OR EXISTS (
			SELECT FROM pg_class c
			WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p')
			AND pg_has_role(current_user, c.relowner, 'MEMBER'))
		FROM pg_roles WHERE rolname = current_user`).Scan(&role, &unsafe)
	if err != nil {
		return fmt.Errorf("connect to the database: %w", err)
	}
	if unsafe {
		return fmt.Errorf("refusing to start: database role %q can bypass tenant isolation; use %s", role, database.AppRole)
	}

	want, err := database.LatestVersion()
	if err != nil {
		return err
	}
	var got int
	if err := s.pool.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM schema_migration`).Scan(&got); err != nil {
		return fmt.Errorf("the database is not set up; run \"openfmr migrate\": %w", err)
	}
	if got != want {
		return fmt.Errorf("the database is at version %d but this program needs %d; run \"openfmr migrate\"", got, want)
	}
	s.params, err = loadSearchParams(ctx, s.pool)
	return err
}

// Issuer is a login server that a tenant trusts.
type Issuer struct {
	Audience     string // that its tokens must name
	PatientClaim string // the claim that names the patient for patient/ scopes
	TeamClaim    string // the claim that names the teams of a user; empty means none does
	AllPatients  bool   // its users reach every patient, unless the tenant has an entry for them
}

// LookupIssuer returns the tenant and what it expects from this issuer.
// It returns [ErrNotFound] unless the tenant is active and the issuer is registered for it.
func (s *Store) LookupIssuer(ctx context.Context, slug, issuer string) (Tenant, Issuer, error) {
	t := Tenant{Slug: slug}
	var i Issuer
	var zone string
	err := s.pool.QueryRow(ctx, `
		SELECT t.tenant_id, t.timezone, t.refuse_profile_errors, t.own_search, i.audience, i.patient_claim, i.team_claim, i.all_patients FROM tenant t JOIN tenant_issuer i USING (tenant_id)
		WHERE t.slug = $1 AND i.issuer = $2 AND t.status = 'active'`, slug, issuer).Scan(&t.id, &zone, &t.RefuseProfileErrors, &t.ownSearch, &i.Audience, &i.PatientClaim, &i.TeamClaim, &i.AllPatients)
	if errors.Is(err, pgx.ErrNoRows) {
		return Tenant{}, Issuer{}, ErrNotFound
	} else if err != nil {
		return Tenant{}, Issuer{}, err
	}
	if t.Zone, err = time.LoadLocation(zone); err != nil {
		return Tenant{}, Issuer{}, fmt.Errorf("tenant %s: %w", slug, err)
	}
	return t, i, nil
}

// PublicTenant returns a tenant that shows its /metadata to everybody. For any other it returns
// [ErrNotFound], whether the tenant exists or not.
func (s *Store) PublicTenant(ctx context.Context, slug string) (Tenant, error) {
	t := Tenant{Slug: slug, Zone: time.UTC}
	err := s.pool.QueryRow(ctx, `SELECT tenant_id, own_search FROM tenant WHERE slug = $1 AND public_metadata AND status = 'active'`, slug).Scan(&t.id, &t.ownSearch)
	if errors.Is(err, pgx.ErrNoRows) {
		return Tenant{}, ErrNotFound
	}
	return t, err
}

// Tx is one database transaction that can only see one tenant, and in it only what its caller may reach.
type Tx struct {
	tx     pgx.Tx
	tenant int
	access access
	codecs *codecs
	params *searchParams

	definitions *definitionCache
	own         *ownParams // from packages; nil if there are none
	ownCache    *ownCache
	notify      bool // a webhook must be told about a change
}

// InTenant runs fn in a transaction for one tenant and one caller. If fn returns an error, nothing
// is saved. It returns [ErrNoAccess] without running fn when the caller may reach nothing.
func (s *Store) InTenant(ctx context.Context, t Tenant, c Caller, fn func(*Tx) error) error {
	if t.id == 0 {
		return errors.New("store: no tenant")
	}
	var x *Tx
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		x = &Tx{tx: tx, tenant: t.id, codecs: s.codecs, params: s.params, definitions: s.definitions, ownCache: s.own}
		if err := x.findAccess(ctx, c); err != nil {
			return err
		}
		return fn(x)
	})
	if err == nil && x.notify {
		select {
		case s.changed <- struct{}{}:
		default: // somebody has yet to look, and will find this change too
		}
	}
	return err
}

// Audit saves an audit record in its own transaction, for a request that was refused or failed.
func (s *Store) Audit(ctx context.Context, t Tenant, e AuditEntry) error {
	// The caller of this transaction is the server itself, and saving the record is all it does.
	return s.InTenant(ctx, t, Caller{AllPatients: true}, func(tx *Tx) error { return tx.Audit(ctx, e) })
}

// now is the time to record for a change. FHIR clients commonly handle milliseconds.
func now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }
