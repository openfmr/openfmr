// Package auth decides who is calling, from an OpenID Connect access token.
package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/store"
)

// ErrUnauthenticated means the token is missing or can't be trusted.
// The wrapped reason is for the security log, not for the caller.
var ErrUnauthenticated = errors.New("not authenticated")

// ErrUnavailable means the login server or database could not be reached, so nothing was decided.
var ErrUnavailable = errors.New("login check unavailable")

// Issuers finds which login servers a tenant trusts. [store.Store] provides it.
type Issuers interface {
	LookupIssuer(ctx context.Context, slug, issuer string) (store.Tenant, store.Issuer, error)
}

// Principal is an authenticated caller.
type Principal struct {
	Tenant   store.Tenant
	Issuer   string
	Subject  string
	ClientID string
	Scopes   []string

	Patient     string   // the patient that the token names for patient/ scopes, if it does
	Teams       []string // the teams that the token puts the user in
	AllPatients bool     // the login server's users reach every patient, unless the tenant lists some for them
}

// Authenticator checks tokens. It remembers each login server's signing keys.
type Authenticator struct {
	issuers Issuers
	client  *http.Client

	mu        sync.Mutex
	providers map[string]*oidc.Provider
}

// New returns an Authenticator that trusts the issuers registered for each tenant.
func New(issuers Issuers) *Authenticator {
	return &Authenticator{
		issuers:   issuers,
		client:    &http.Client{Timeout: 10 * time.Second},
		providers: map[string]*oidc.Provider{},
	}
}

// Authenticate checks an Authorization header for one tenant.
//
// The issuer named in the token is only used to look up whether this tenant trusts it.
// Nothing else in the token is believed until its signature has been checked.
func (a *Authenticator) Authenticate(ctx context.Context, slug, header string) (Principal, error) {
	scheme, token, _ := strings.Cut(header, " ")
	if !strings.EqualFold(scheme, "Bearer") || token == "" {
		return Principal{}, fmt.Errorf("%w: no bearer token", ErrUnauthenticated)
	}
	issuer, err := claimedIssuer(token)
	if err != nil {
		return Principal{}, fmt.Errorf("%w: %w", ErrUnauthenticated, err)
	}
	tenant, trusted, err := a.issuers.LookupIssuer(ctx, slug, issuer)
	if errors.Is(err, store.ErrNotFound) {
		return Principal{}, fmt.Errorf("%w: issuer is not registered for this tenant", ErrUnauthenticated)
	} else if err != nil {
		return Principal{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	provider, err := a.provider(ctx, issuer)
	if err != nil {
		return Principal{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	// Verify checks the signature, issuer, audience and expiry.
	verified, err := provider.Verifier(&oidc.Config{ClientID: trusted.Audience}).Verify(ctx, token)
	if err != nil {
		return Principal{}, fmt.Errorf("%w: %w", ErrUnauthenticated, err)
	}
	if verified.Subject == "" {
		return Principal{}, fmt.Errorf("%w: token has no subject", ErrUnauthenticated)
	}
	var claims struct {
		Scope    scopeList `json:"scope"`
		Scp      scopeList `json:"scp"` // used by Entra ID and Okta
		ClientID string    `json:"client_id"`
		Azp      string    `json:"azp"`
	}
	if err := verified.Claims(&claims); err != nil {
		return Principal{}, fmt.Errorf("%w: %w", ErrUnauthenticated, err)
	}
	var all map[string]any
	if err := verified.Claims(&all); err != nil {
		return Principal{}, fmt.Errorf("%w: %w", ErrUnauthenticated, err)
	}
	// Anything but one valid id counts as no patient, and then patient/ scopes allow nothing.
	patient, _ := all[trusted.PatientClaim].(string)
	if !fhir.ValidID(patient) {
		patient = ""
	}
	if claims.ClientID == "" {
		claims.ClientID = claims.Azp
	}
	return Principal{
		Tenant:   tenant,
		Issuer:   issuer,
		Subject:  verified.Subject,
		ClientID: claims.ClientID,
		Scopes:   append(claims.Scope, claims.Scp...),

		Patient:     patient,
		Teams:       teams(all, trusted.TeamClaim),
		AllPatients: trusted.AllPatients,
	}, nil
}

// teams reads a claim that holds one name or a list of them. Anything else in it counts for nothing.
func teams(claims map[string]any, name string) (list []string) {
	if name == "" {
		return nil
	}
	switch v := claims[name].(type) {
	case string:
		list = []string{v}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				list = append(list, s)
			}
		}
	}
	return list
}

func (a *Authenticator) provider(ctx context.Context, issuer string) (*oidc.Provider, error) {
	a.mu.Lock()
	p := a.providers[issuer]
	a.mu.Unlock()
	if p != nil {
		return p, nil
	}
	// The provider is kept, so it must not be tied to this one request.
	p, err := oidc.NewProvider(oidc.ClientContext(context.WithoutCancel(ctx), a.client), issuer)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.providers[issuer] = p
	return p, nil
}

// claimedIssuer reads the issuer from a token that has not been verified yet.
func claimedIssuer(token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errors.New("token is not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", errors.New("token is not a JWT")
	}
	var claims struct {
		Issuer string `json:"iss"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Issuer == "" {
		return "", errors.New("token names no issuer")
	}
	return claims.Issuer, nil
}

// scopeList accepts both forms in use: "a b" and ["a", "b"].
type scopeList []string

func (s *scopeList) UnmarshalJSON(b []byte) error {
	var text string
	if json.Unmarshal(b, &text) == nil {
		*s = strings.Fields(text)
		return nil
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return errors.New("scope is neither text nor a list")
	}
	*s = list
	return nil
}
