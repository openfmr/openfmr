// Package devlogin is a small login server for development.
//
// It gives a token to anyone who asks, so it only runs inside "openfmr dev", which only
// listens on this computer. The FHIR server checks its tokens like any others.
package devlogin

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// Audience is the audience in every development token.
const Audience = "openfmr-dev"

const lifetime = 8 * time.Hour

// Issuer signs tokens with a key that lives only as long as the program.
type Issuer struct {
	url string
	key jose.JSONWebKey
}

// New returns an issuer whose address is url, such as http://127.0.0.1:8080/dev.
func New(url string) (*Issuer, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Issuer{url: url, key: jose.JSONWebKey{
		Key: key, KeyID: rand.Text(), Algorithm: string(jose.ES256), Use: "sig",
	}}, nil
}

// Token returns a signed token with these claims added to, or replacing, the usual ones.
func (i *Issuer) Token(claims map[string]any) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: i.key}, nil)
	if err != nil {
		return "", err
	}
	now := time.Now()
	all := map[string]any{
		"iss": i.url, "aud": Audience, "sub": "developer", "client_id": "openfmr-dev",
		"iat": now.Unix(), "exp": now.Add(lifetime).Unix(), "scope": "system/*.cruds",
	}
	for k, v := range claims {
		all[k] = v
	}
	return jwt.Signed(signer).Claims(all).Serialize()
}

// Register adds the login addresses to mux, below the path of the issuer's address.
func (i *Issuer) Register(mux *http.ServeMux) error {
	u, err := url.Parse(i.url)
	if err != nil {
		return err
	}
	mux.HandleFunc("GET "+u.Path+"/.well-known/openid-configuration", localOnly(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{
			"issuer": i.url, "jwks_uri": i.url + "/keys", "token_endpoint": i.url + "/token",
			"authorization_endpoint":                i.url + "/unsupported",
			"response_types_supported":              []string{"token"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{string(jose.ES256)},
		})
	}))
	mux.HandleFunc("GET "+u.Path+"/keys", localOnly(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{i.key.Public()}})
	}))
	mux.HandleFunc("POST "+u.Path+"/token", localOnly(func(w http.ResponseWriter, r *http.Request) {
		claims := map[string]any{} // whatever the developer wants to try
		for _, name := range []string{"scope", "sub", "patient"} {
			if v := r.PostFormValue(name); v != "" {
				claims[name] = v
			}
		}
		if v := r.PostFormValue("groups"); v != "" {
			claims["groups"] = strings.Split(v, ",")
		}
		token, err := i.Token(claims)
		if err != nil {
			http.Error(w, "could not make a token", http.StatusInternalServerError)
			return
		}
		reply(w, map[string]any{"access_token": token, "token_type": "Bearer", "expires_in": int(lifetime.Seconds())})
	}))
	return nil
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// localOnly refuses requests that reached this computer under another name. Without it,
// a web page could point its own domain at 127.0.0.1 and read a token.
func localOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			http.Error(w, "development login only answers on this computer", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}
