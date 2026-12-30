// Package admin is the web API for managing tenants, their login servers and who may reach which
// patients. It uses the owner of the database, so it runs apart from the FHIR server, as a program
// with its own address and login. See docs/design/0002-engine-and-products.md.
package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openfmr/openfmr/internal/auth"
	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/notify"
	"github.com/openfmr/openfmr/internal/packages"
	"github.com/openfmr/openfmr/internal/store"
)

// The scopes that a token needs. Manage includes View.
const (
	View   = "openfmr.view"
	Manage = "openfmr.manage"
)

const (
	maxBody = 2 << 20
	maxPage = 1000
)

// Login is the one login server whose tokens are accepted here. It is not taken from a tenant,
// because otherwise a tenant's login server could give itself rights over all of them.
type Login struct{ Issuer, Audience string }

// LookupIssuer makes Login the only issuer that [auth.Authenticator] trusts.
func (l Login) LookupIssuer(_ context.Context, _, issuer string) (store.Tenant, store.Issuer, error) {
	if l.Issuer == "" || l.Audience == "" || issuer != l.Issuer {
		return store.Tenant{}, store.Issuer{}, store.ErrNotFound
	}
	return store.Tenant{}, store.Issuer{Audience: l.Audience}, nil
}

// Server answers management requests.
type Server struct {
	pool *pgxpool.Pool // as the owner of the database
	auth *auth.Authenticator
	log  *slog.Logger

	// AnyHTTP lets webhooks use addresses without encryption. Only for "openfmr dev".
	AnyHTTP bool
}

// New returns a Server. The pool must be connected as the owner role.
func New(pool *pgxpool.Pool, login Login, log *slog.Logger) *Server {
	return &Server{pool: pool, auth: auth.New(login), log: log}
}

type call struct {
	*http.Request
	conn    *pgx.Conn
	anyHTTP bool
}

func (c call) tenant() string { return c.PathValue("tenant") }

// routes are all addresses, with the scope that each needs. api/admin.openapi.json describes them.
var routes = []struct {
	Pattern, Scope string
	run            func(context.Context, call) (any, error)
}{
	{"GET /admin/v1/tenants", View, listTenants},
	{"POST /admin/v1/tenants", Manage, createTenant},
	{"GET /admin/v1/tenants/{tenant}", View, showTenant},
	{"PATCH /admin/v1/tenants/{tenant}", Manage, changeTenant},
	{"GET /admin/v1/tenants/{tenant}/issuers", View, listIssuers},
	{"POST /admin/v1/tenants/{tenant}/issuers", Manage, setIssuer},
	{"GET /admin/v1/tenants/{tenant}/access", View, listAccess},
	{"GET /admin/v1/tenants/{tenant}/access/user", View, showAccess},
	{"PUT /admin/v1/tenants/{tenant}/access/user", Manage, setAccess},
	{"PATCH /admin/v1/tenants/{tenant}/access/user", Manage, changeAccess},
	{"GET /admin/v1/tenants/{tenant}/teams", View, listTeams},
	{"GET /admin/v1/tenants/{tenant}/teams/{team}", View, showTeam},
	{"PUT /admin/v1/tenants/{tenant}/teams/{team}", Manage, setTeam},
	{"PATCH /admin/v1/tenants/{tenant}/teams/{team}", Manage, changeTeam},
	{"DELETE /admin/v1/tenants/{tenant}/teams/{team}", Manage, deleteTeam},
	{"GET /admin/v1/tenants/{tenant}/emergencies", View, listEmergencies},
	{"PATCH /admin/v1/tenants/{tenant}/emergencies/{emergency}", Manage, changeEmergency},
	{"GET /admin/v1/tenants/{tenant}/packages", View, listPackages},
	{"PUT /admin/v1/tenants/{tenant}/packages/{package}", Manage, usePackage},
	{"DELETE /admin/v1/tenants/{tenant}/packages/{package}", Manage, stopPackage},
	{"GET /admin/v1/tenants/{tenant}/search-parameters", View, listSearchParameters},
	{"GET /admin/v1/tenants/{tenant}/webhooks", View, listWebhooks},
	{"POST /admin/v1/tenants/{tenant}/webhooks", Manage, createWebhook},
	{"PATCH /admin/v1/tenants/{tenant}/webhooks/{webhook}", Manage, changeWebhook},
	{"DELETE /admin/v1/tenants/{tenant}/webhooks/{webhook}", Manage, deleteWebhook},
	{"POST /admin/v1/tenants/{tenant}/webhooks/{webhook}/retry", Manage, retryWebhook},
	{"GET /admin/v1/packages", View, listPackages},
}

// Register adds the addresses to mux.
func (s *Server) Register(mux *http.ServeMux) {
	for _, r := range routes {
		mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, hr *http.Request) { s.serve(w, hr, r.Scope, r.run) })
	}
}

// Ready reports whether the database answers.
func (s *Server) Ready(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *Server) serve(w http.ResponseWriter, r *http.Request, scope string, run func(context.Context, call) (any, error)) {
	id := rand.Text()
	h := w.Header()
	h.Set("X-Request-Id", id)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	defer func() {
		if p := recover(); p != nil {
			s.log.Error("panic", "request", id, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			fail(w, http.StatusInternalServerError, "something went wrong on the server")
		}
	}()

	who, err := s.auth.Authenticate(r.Context(), "", r.Header.Get("Authorization"))
	if err != nil {
		s.log.Warn("management login failed", "request", id, "from", r.RemoteAddr, "reason", err)
		if errors.Is(err, auth.ErrUnavailable) {
			fail(w, http.StatusServiceUnavailable, "the server can't answer right now; try again shortly")
			return
		}
		h.Set("WWW-Authenticate", "Bearer")
		fail(w, http.StatusUnauthorized, "a valid access token is required")
		return
	}
	if !slices.Contains(who.Scopes, Manage) && !(scope == View && slices.Contains(who.Scopes, View)) {
		s.log.Warn("management request denied", "request", id, "subject", who.Subject, "method", r.Method, "path", r.URL.Path)
		fail(w, http.StatusForbidden, "the access token needs the scope "+scope)
		return
	}

	actor := store.Actor{RequestID: id, Issuer: who.Issuer, Subject: who.Subject, ClientID: who.ClientID}
	if addr, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		actor.SourceIP = addr.Addr().Unmap()
	}
	// Read before a connection is taken, so that a slow caller can't hold one.
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		fail(w, http.StatusBadRequest, "the body could not be read, or is larger than 2 MB")
		return
	}
	ctx, cancel := context.WithTimeout(store.WithActor(r.Context(), actor), 30*time.Second)
	defer cancel()
	conn, err := s.pool.Acquire(ctx)
	var answer any
	if err == nil {
		defer conn.Release()
		answer, err = run(ctx, call{r.WithContext(context.WithValue(ctx, bodyKey{}, body)), conn.Conn(), s.AnyHTTP})
	}
	var refusal *database.Refusal
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &refusal):
		status := http.StatusBadRequest
		if refusal.Missing {
			status = http.StatusNotFound
		} else if refusal.Exists {
			status = http.StatusConflict
		}
		fail(w, status, refusal.Message)
	case errors.As(err, &pgErr) && pgErr.Code == "22021":
		fail(w, http.StatusBadRequest, "there is a character that can't be saved")
	case err != nil:
		s.log.Error("management request failed", "request", id, "error", err)
		fail(w, http.StatusInternalServerError, "something went wrong on the server")
	case answer == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		status := http.StatusOK
		if c, ok := answer.(created); ok {
			status, answer = http.StatusCreated, c.what
		}
		reply(w, status, answer)
	}
}

type created struct{ what any }

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, text string) {
	reply(w, status, map[string]string{"error": text})
}

func refuse(text string) error { return &database.Refusal{Message: text} }

type bodyKey struct{}

// read understands the body. Unknown names are errors, so that a spelling mistake is not ignored.
func (c call) read(v any) error {
	body, _ := c.Context().Value(bodyKey{}).([]byte)
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return refuse("the body must be a JSON object")
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return refuse("the body is not as expected: " + err.Error())
	}
	return nil
}

// ---- Tenants ----

type tenant struct {
	Slug                string    `json:"slug"`
	Name                string    `json:"name"`
	Timezone            string    `json:"timezone"`
	Suspended           bool      `json:"suspended"`
	RefuseProfileErrors bool      `json:"refuseProfileErrors"`
	AuditDays           int       `json:"auditDays"`
	Follows             []string  `json:"follows"`
	PublicMetadata      bool      `json:"publicMetadata"`
	Created             time.Time `json:"created"`
}

func listTenants(ctx context.Context, c call) (any, error) {
	list, err := store.ListTenants(ctx, c.conn)
	tenants := []tenant{}
	for _, t := range list {
		tenants = append(tenants, tenant(t))
	}
	return map[string]any{"tenants": tenants}, err
}

func showTenant(ctx context.Context, c call) (any, error) {
	t, err := store.ShowTenant(ctx, c.conn, c.tenant())
	return tenant(t), err
}

func createTenant(ctx context.Context, c call) (any, error) {
	var b struct{ Slug, Name, Timezone string }
	if err := c.read(&b); err != nil {
		return nil, err
	}
	if err := store.CreateTenant(ctx, c.conn, store.TenantInfo{Slug: b.Slug, Name: b.Name, Timezone: b.Timezone}); err != nil {
		return nil, err
	}
	t, err := store.ShowTenant(ctx, c.conn, b.Slug)
	return created{tenant(t)}, err
}

func changeTenant(ctx context.Context, c call) (any, error) {
	var b struct {
		Name                *string
		Suspended           *bool
		RefuseProfileErrors *bool
		AuditDays           *int
		Follows             *[]string
		PublicMetadata      *bool
	}
	if err := c.read(&b); err != nil {
		return nil, err
	}
	if err := store.ChangeTenant(ctx, c.conn, c.tenant(), store.TenantChange(b)); err != nil {
		return nil, err
	}
	return showTenant(ctx, c)
}

// ---- Login servers ----

type issuer struct {
	Issuer       string  `json:"issuer"`
	Audience     string  `json:"audience"`
	Users        string  `json:"users"`
	PatientClaim string  `json:"patientClaim"`
	TeamClaim    *string `json:"teamClaim"`
}

func listIssuers(ctx context.Context, c call) (any, error) {
	list, err := store.ListIssuers(ctx, c.conn, c.tenant())
	issuers := []issuer{}
	for _, i := range list {
		issuers = append(issuers, issuer(i))
	}
	return map[string]any{"issuers": issuers}, err
}

func setIssuer(ctx context.Context, c call) (any, error) {
	var b issuer
	if err := c.read(&b); err != nil {
		return nil, err
	}
	return nil, store.SetIssuer(ctx, c.conn, c.tenant(), store.IssuerInfo(b))
}

// ---- Access ----

func (c call) accessKey() store.AccessKey {
	q := c.URL.Query()
	return store.AccessKey{Tenant: c.tenant(), Issuer: q.Get("issuer"), Subject: q.Get("user")}
}

func listAccess(ctx context.Context, c call) (any, error) {
	var after store.AccessUser
	if from := c.URL.Query().Get("after"); from != "" {
		b, err := base64.RawURLEncoding.DecodeString(from)
		var pair [2]string
		if err != nil || json.Unmarshal(b, &pair) != nil {
			return nil, refuse("after must be the next of the page before")
		}
		after.Issuer, after.Subject = pair[0], pair[1]
	}
	list, err := store.ListAccess(ctx, c.conn, c.tenant(), after, maxPage+1)
	if err != nil {
		return nil, err
	}
	answer := map[string]any{}
	if len(list) > maxPage {
		list = list[:maxPage]
		b, _ := json.Marshal([2]string{list[maxPage-1].Issuer, list[maxPage-1].Subject})
		answer["next"] = base64.RawURLEncoding.EncodeToString(b)
	}
	users := []any{}
	for _, u := range list {
		users = append(users, map[string]any{"issuer": u.Issuer, "user": u.Subject, "allPatients": u.AllPatients, "patients": u.Patients})
	}
	answer["users"] = users
	return answer, nil
}

type rule struct {
	AllPatients bool     `json:"allPatients"`
	Patients    []string `json:"patients"`
}

func showAccess(ctx context.Context, c call) (any, error) {
	r, err := store.ReadAccess(ctx, c.conn, c.accessKey())
	return rule(r), err
}

func setAccess(ctx context.Context, c call) (any, error) {
	var b rule
	if err := c.read(&b); err != nil {
		return nil, err
	}
	if !b.AllPatients && b.Patients == nil { // {} must not take everything away
		return nil, refuse("send allPatients or a list of patients, which may be empty")
	}
	return nil, store.SetAccess(ctx, c.conn, c.accessKey(), store.AccessRule(b))
}

func changeAccess(ctx context.Context, c call) (any, error) {
	var b struct{ Add, Remove []string }
	if err := c.read(&b); err != nil {
		return nil, err
	}
	switch {
	case len(b.Add) > 0 && len(b.Remove) == 0:
		return nil, store.AddAccess(ctx, c.conn, c.accessKey(), b.Add)
	case len(b.Remove) > 0 && len(b.Add) == 0:
		return nil, store.RemoveAccess(ctx, c.conn, c.accessKey(), b.Remove)
	}
	return nil, refuse("send either add or remove, with patient ids")
}

// ---- Teams ----

type teamRule struct {
	Organization []string `json:"organization"`
	Visit        []string `json:"visit"`
	CareTeam     []string `json:"careTeam"`
	KeepDays     int      `json:"keepDays"`
	NewPatients  bool     `json:"newPatients"`

	EmergencyHours int `json:"emergencyHours"`
}

type teamUser struct {
	Issuer string `json:"issuer"`
	User   string `json:"user"`
}

func listTeams(ctx context.Context, c call) (any, error) {
	list, err := store.ListTeams(ctx, c.conn, c.tenant())
	teams := []any{}
	for _, t := range list {
		teams = append(teams, struct {
			Name string `json:"name"`
			teamRule
			Users    int `json:"users"`
			Patients int `json:"patients"`
		}{t.Name, teamRule(t.TeamRule), t.Users, t.Patients})
	}
	return map[string]any{"teams": teams}, err
}

func showTeam(ctx context.Context, c call) (any, error) {
	t, err := store.ShowTeam(ctx, c.conn, c.tenant(), c.PathValue("team"))
	users := []teamUser{}
	for _, u := range t.Users {
		users = append(users, teamUser(u))
	}
	return struct {
		Name string `json:"name"`
		teamRule
		Users    []teamUser `json:"users"`
		Patients []string   `json:"patients"`
	}{t.Name, teamRule(t.TeamRule), users, t.Patients}, err
}

func setTeam(ctx context.Context, c call) (any, error) {
	var b teamRule
	if err := c.read(&b); err != nil {
		return nil, err
	}
	return nil, store.SetTeam(ctx, c.conn, c.tenant(), c.PathValue("team"), store.TeamRule(b))
}

func changeTeam(ctx context.Context, c call) (any, error) {
	var b struct {
		AddUsers, RemoveUsers       []teamUser
		AddPatients, RemovePatients []string
	}
	if err := c.read(&b); err != nil {
		return nil, err
	}
	change := store.TeamChange{AddPatients: b.AddPatients, RemovePatients: b.RemovePatients}
	for _, u := range b.AddUsers {
		change.AddUsers = append(change.AddUsers, store.TeamUser(u))
	}
	for _, u := range b.RemoveUsers {
		change.RemoveUsers = append(change.RemoveUsers, store.TeamUser(u))
	}
	return nil, store.ChangeTeam(ctx, c.conn, c.tenant(), c.PathValue("team"), change)
}

func deleteTeam(ctx context.Context, c call) (any, error) {
	return nil, store.DeleteTeam(ctx, c.conn, c.tenant(), c.PathValue("team"))
}

// ---- Emergency access ----

func listEmergencies(ctx context.Context, c call) (any, error) {
	q := c.URL.Query()
	list, err := store.ListEmergencies(ctx, c.conn, c.tenant(), q.Get("all") == "true", q.Get("after"), maxPage+1)
	if err != nil {
		return nil, err
	}
	answer := map[string]any{}
	if len(list) > maxPage {
		list = list[:maxPage]
		answer["next"] = list[maxPage-1].ID
	}
	found := []any{}
	for _, e := range list {
		o := map[string]any{"id": e.ID, "issuer": e.Issuer, "user": e.User, "clientId": e.ClientID, "patient": e.Patient, "reason": e.Reason,
			"started": e.Started.UTC(), "ends": e.Ends.UTC(), "reviewed": e.Reviewed != nil}
		if e.Reviewed != nil {
			o["reviewedAt"], o["reviewedBy"], o["note"] = e.Reviewed.UTC(), e.ReviewedBy, e.Note
		}
		found = append(found, o)
	}
	answer["emergencies"] = found
	return answer, nil
}

func changeEmergency(ctx context.Context, c call) (any, error) {
	var b struct {
		End, Reviewed bool
		Note          string
	}
	if err := c.read(&b); err != nil {
		return nil, err
	}
	if b.Note != "" && !b.Reviewed {
		return nil, refuse("a note needs reviewed")
	}
	change := store.EmergencyChange{End: b.End}
	if b.Reviewed {
		change.Review = &b.Note
	}
	return nil, store.ChangeEmergency(ctx, c.conn, c.tenant(), c.PathValue("emergency"), change)
}

// ---- Packages ----

func listPackages(ctx context.Context, c call) (any, error) {
	list, err := store.ListPackages(ctx, c.conn, c.tenant())
	found := []any{}
	for _, p := range list {
		o := map[string]any{"name": p.Name, "version": p.Version, "definitions": p.Definitions, "missing": p.Missing}
		if c.tenant() != "" {
			o["chosen"] = p.Chosen
		}
		found = append(found, o)
	}
	return map[string]any{"packages": found}, err
}

func usePackage(ctx context.Context, c call) (any, error) {
	return nil, c.changePackage(ctx, store.UsePackage)
}

func stopPackage(ctx context.Context, c call) (any, error) {
	return nil, c.changePackage(ctx, store.StopPackage)
}

func (c call) changePackage(ctx context.Context, change func(context.Context, *pgx.Conn, string, packages.ID) error) error {
	id, err := packages.ParseID(c.PathValue("package"))
	if err != nil {
		return refuse(err.Error())
	}
	return change(ctx, c.conn, c.tenant(), id)
}

func listSearchParameters(ctx context.Context, c call) (any, error) {
	list, err := store.ListOwnSearch(ctx, c.conn, c.tenant())
	found := []any{}
	for _, p := range list {
		o := map[string]any{"type": p.Type, "code": p.Code, "kind": p.Kind, "url": p.URL, "status": p.Status}
		if p.Problem != "" {
			o["problem"] = p.Problem
		}
		found = append(found, o)
	}
	return map[string]any{"searchParameters": found}, err
}

// ---- Webhooks ----

// checkAddress requires HTTPS, because ids of patients are sent there.
func (c call) checkAddress(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || len(address) > 2000 {
		return refuse("url must be a web address, without a user name")
	}
	ip := net.ParseIP(u.Hostname())
	local := u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && (local || c.anyHTTP)) {
		return refuse("url must use https")
	}
	return nil
}

func listWebhooks(ctx context.Context, c call) (any, error) {
	list, err := store.ListWebhooks(ctx, c.conn, c.tenant())
	hooks := []any{}
	for _, w := range list {
		hooks = append(hooks, map[string]any{"name": w.Name, "url": w.URL, "types": w.Types, "active": w.Active, "created": w.Created,
			"waiting": w.Waiting, "failed": w.Failed, "lastError": w.LastError})
	}
	return map[string]any{"webhooks": hooks}, err
}

func createWebhook(ctx context.Context, c call) (any, error) {
	var b struct {
		Name, URL string
		Types     []string
	}
	if err := c.read(&b); err != nil {
		return nil, err
	}
	if err := c.checkAddress(b.URL); err != nil {
		return nil, err
	}
	secret, err := store.CreateWebhook(ctx, c.conn, c.tenant(), store.WebhookInfo{Name: b.Name, URL: b.URL, Types: b.Types})
	return created{map[string]string{"name": b.Name, "secret": notify.Secret(secret)}}, err
}

func changeWebhook(ctx context.Context, c call) (any, error) {
	var b struct {
		URL    *string
		Types  *[]string
		Active *bool
	}
	if err := c.read(&b); err != nil {
		return nil, err
	}
	if b.URL != nil {
		if err := c.checkAddress(*b.URL); err != nil {
			return nil, err
		}
	}
	return nil, store.ChangeWebhook(ctx, c.conn, c.tenant(), c.PathValue("webhook"), store.WebhookChange(b))
}

func deleteWebhook(ctx context.Context, c call) (any, error) {
	return nil, store.DeleteWebhook(ctx, c.conn, c.tenant(), c.PathValue("webhook"))
}

func retryWebhook(ctx context.Context, c call) (any, error) {
	return nil, store.RetryWebhook(ctx, c.conn, c.tenant(), c.PathValue("webhook"))
}
