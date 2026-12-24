package auth_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openfmr/openfmr/internal/auth"
	"github.com/openfmr/openfmr/internal/devlogin"
	"github.com/openfmr/openfmr/internal/store"
)

// trust maps "slug issuer" to an audience.
type trust map[string]string

func (m trust) LookupIssuer(_ context.Context, slug, issuer string) (store.Tenant, string, error) {
	if aud, ok := m[slug+" "+issuer]; ok {
		return store.Tenant{Slug: slug}, aud, nil
	}
	return store.Tenant{}, "", store.ErrNotFound
}

func startIssuer(t *testing.T) (*devlogin.Issuer, string, *httptest.Server) {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	url := srv.URL + "/dev"
	issuer, err := devlogin.New(url)
	if err != nil {
		t.Fatal(err)
	}
	if err := issuer.Register(mux); err != nil {
		t.Fatal(err)
	}
	return issuer, url, srv
}

func token(t *testing.T, i *devlogin.Issuer, claims map[string]any) string {
	t.Helper()
	s, err := i.Token(claims)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAuthenticate(t *testing.T) {
	good, goodURL, _ := startIssuer(t)
	other, otherURL, _ := startIssuer(t)
	impostor, err := devlogin.New(goodURL) // same name, different key
	if err != nil {
		t.Fatal(err)
	}
	a := auth.New(trust{"clinic " + goodURL: devlogin.Audience, "rival " + otherURL: devlogin.Audience})

	valid := token(t, good, nil)
	head, rest, _ := strings.Cut(valid, ".")
	_, signature, _ := strings.Cut(rest, ".")
	encode := base64.RawURLEncoding.EncodeToString
	forged := encode([]byte(`{"iss":"` + goodURL + `","aud":"openfmr-dev","sub":"admin","exp":99999999999}`))

	tests := []struct {
		name, slug, header string
		want               error
	}{
		{"valid", "clinic", "Bearer " + valid, nil},
		{"scheme in lower case", "clinic", "bearer " + valid, nil},
		{"no header", "clinic", "", auth.ErrUnauthenticated},
		{"wrong scheme", "clinic", "Basic " + valid, auth.ErrUnauthenticated},
		{"not a JWT", "clinic", "Bearer x.y", auth.ErrUnauthenticated},
		{"another tenant's token", "clinic", "Bearer " + token(t, other, nil), auth.ErrUnauthenticated},
		{"valid token at another tenant", "rival", "Bearer " + valid, auth.ErrUnauthenticated},
		{"unknown tenant", "nobody", "Bearer " + valid, auth.ErrUnauthenticated},
		{"signed with another key", "clinic", "Bearer " + token(t, impostor, nil), auth.ErrUnauthenticated},
		{"changed content", "clinic", "Bearer " + head + "." + forged + "." + signature, auth.ErrUnauthenticated},
		{"no signature", "clinic", "Bearer " + encode([]byte(`{"alg":"none"}`)) + "." + forged + ".", auth.ErrUnauthenticated},
		{"expired", "clinic", "Bearer " + token(t, good, map[string]any{"exp": time.Now().Add(-time.Hour).Unix()}), auth.ErrUnauthenticated},
		{"no expiry", "clinic", "Bearer " + token(t, good, map[string]any{"exp": nil}), auth.ErrUnauthenticated},
		{"not valid yet", "clinic", "Bearer " + token(t, good, map[string]any{"nbf": time.Now().Add(time.Hour).Unix()}), auth.ErrUnauthenticated},
		{"wrong audience", "clinic", "Bearer " + token(t, good, map[string]any{"aud": "other"}), auth.ErrUnauthenticated},
		{"no subject", "clinic", "Bearer " + token(t, good, map[string]any{"sub": ""}), auth.ErrUnauthenticated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := a.Authenticate(t.Context(), tt.slug, tt.header)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if err == nil && (p.Subject != "developer" || p.Tenant.Slug != "clinic" || !p.Can(auth.Read, "Patient")) {
				t.Errorf("principal = %+v", p)
			}
			if err != nil && len(tt.header) > 40 && strings.Contains(err.Error(), tt.header[10:40]) {
				t.Error("the error contains the token")
			}
		})
	}
}

func TestLoginServerDown(t *testing.T) {
	issuer, url, srv := startIssuer(t)
	valid := token(t, issuer, nil)
	srv.Close()
	_, err := auth.New(trust{"clinic " + url: devlogin.Audience}).Authenticate(t.Context(), "clinic", "Bearer "+valid)
	if !errors.Is(err, auth.ErrUnavailable) {
		t.Errorf("error = %v, want ErrUnavailable", err)
	}
}

func TestCan(t *testing.T) {
	for _, tt := range []struct{ scope, allowed string }{
		{"system/Patient.read", "rs"},
		{"user/Patient.write", "cud"},
		{"system/*.*", "cruds"},
		{"system/Patient.cruds", "cruds"},
		{"system/Patient.rs", "rs"},
		{"system/Observation.cruds", ""},
		{"patient/Patient.rs", ""},
		{"system/Patient.rs?active=true", ""},
		{"system/Patient.", ""},
		{"system/Patient", ""},
		{"system/Patient.sr", ""},
		{"openid", ""},
	} {
		p := auth.Principal{Scopes: []string{tt.scope}}
		var got string
		for _, l := range "cruds" {
			if p.Can(auth.Permission(l), "Patient") {
				got += string(l)
			}
		}
		if got != tt.allowed {
			t.Errorf("%s allows %q, want %q", tt.scope, got, tt.allowed)
		}
	}
}

func TestDevLoginOnlyAnswersLocalNames(t *testing.T) {
	_, url, _ := startIssuer(t)
	for host, want := range map[string]int{"127.0.0.1": 200, "localhost:8080": 200, "[::1]:8080": 200, "evil.example.org": 403, "127.0.0.1.evil.example": 403} {
		r, _ := http.NewRequest("POST", url+"/token", nil)
		r.Host = host
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("%s: status %d, want %d", host, res.StatusCode, want)
		}
	}
}
