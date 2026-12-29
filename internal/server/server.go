// Package server answers FHIR requests over HTTP.
package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/openfmr/openfmr/internal/auth"
	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/store"
)

const maxBody = 2 << 20 // 2 MiB

// Server handles requests for every tenant.
type Server struct {
	store     *store.Store
	auth      *auth.Authenticator
	log       *slog.Logger
	publicURL string // how clients reach the server, with no slash at the end
	version   string
}

// New returns a Server. publicURL is used in links; the Host header is never trusted for this.
func New(s *store.Store, a *auth.Authenticator, log *slog.Logger, publicURL, version string) *Server {
	return &Server{store: s, auth: a, log: log, publicURL: strings.TrimSuffix(publicURL, "/"), version: version}
}

// Register adds the server's addresses to mux.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /readyz", s.ready)
	mux.HandleFunc("/{tenant}/fhir/{rest...}", s.serveFHIR)
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		s.log.Error("database is not reachable", "error", err)
		http.Error(w, "database is not reachable", http.StatusServiceUnavailable)
		return
	}
	fmt.Fprintln(w, "ok")
}

// request is one FHIR request, together with what is known about it so far.
type request struct {
	*http.Request
	id        string // for matching responses, logs and audit records
	base      string // FHIR address of the tenant
	principal auth.Principal
	action    action
	document  store.Document // the checked body of a create or update
	form      url.Values     // the parameters of a search
	findings  []any          // what $validate found
}

// action is what the caller wants to do. It decides the permission and is written to the audit record.
type action struct {
	name       string
	permission auth.Permission
	typ, id    string // the resource type and id in the address
	version    string // the version in the address
	run        func(*Server, *request, *store.Tx) (*response, error)
}

// response is held back until its audit record is saved.
type response struct {
	status  int
	body    []byte
	record  *store.Record // sets the version headers and the audit details
	about   []string      // ids of the patients it shows or changes, for the audit record
	headers map[string]string
}

func (s *Server) serveFHIR(w http.ResponseWriter, hr *http.Request) {
	r := &request{Request: hr, id: rand.Text(), base: s.publicURL + "/" + hr.PathValue("tenant") + "/fhir"}
	h := w.Header()
	h.Set("X-Request-Id", r.id)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	defer func() {
		if p := recover(); p != nil {
			s.log.Error("panic", "request", r.id, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			s.write(w, r, problemResponse(errInternal))
		}
	}()

	if hr.PathValue("rest") == "metadata" && (hr.Method == "GET" || hr.Method == "HEAD") {
		s.write(w, r, s.metadata(r))
		return
	}
	principal, err := s.auth.Authenticate(hr.Context(), hr.PathValue("tenant"), hr.Header.Get("Authorization"))
	if err != nil {
		s.write(w, r, s.loginFailed(r, err))
		return
	}
	r.principal = principal
	s.write(w, r, s.handle(r))
}

// loginFailed answers a caller who could not be identified. There is nobody to name in an
// audit record, so this goes to the security log, without the token. The answer is the
// same whether or not the tenant exists.
func (s *Server) loginFailed(r *request, err error) *response {
	s.log.Warn("login failed", "request", r.id, "tenant", r.PathValue("tenant"), "from", r.RemoteAddr, "reason", err)
	if errors.Is(err, auth.ErrUnavailable) {
		return problemResponse(errBusy)
	}
	res := problemResponse(&problem{http.StatusUnauthorized, "login", "a valid access token is required", nil})
	res.headers = map[string]string{"WWW-Authenticate": "Bearer"}
	return res
}

// handle runs an identified caller's request and makes sure it is audited.
func (s *Server) handle(r *request) *response {
	action, err := route(r)
	r.action = action
	if err == nil && !r.principal.Can(action.permission, action.typ) {
		err = errForbidden
	}
	if err == nil {
		err = checkFormat(r)
	}
	if err == nil {
		// Before the transaction, so that a slow client can't hold a database connection.
		err = readRequest(r)
	}
	var res *response
	if err == nil {
		err = s.store.InTenant(r.Context(), r.principal.Tenant, r.principal.Caller(), func(tx *store.Tx) error {
			if res, err = action.run(s, r, tx); err != nil {
				return err
			}
			// Same transaction: if the audit record can't be saved, the change isn't either.
			return tx.Audit(r.Context(), auditEntry(r, "success", res))
		})
	}
	if err == nil {
		return res
	}

	p := s.explain(r, err)
	outcome := "error"
	if p.status == http.StatusForbidden || errors.Is(err, store.ErrHidden) {
		outcome = "denied"
	}
	// The request's own transaction was undone, so its audit record needs another one.
	// It must be saved even if the caller has gone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	if err := s.store.Audit(ctx, r.principal.Tenant, auditEntry(r, outcome, nil)); err != nil {
		s.log.Error("could not save an audit record", "request", r.id, "outcome", outcome, "error", err)
		return problemResponse(errBusy)
	}
	return problemResponse(p)
}

func auditEntry(r *request, outcome string, res *response) store.AuditEntry {
	e := store.AuditEntry{
		RequestID: r.id,
		Issuer:    r.principal.Issuer,
		Subject:   r.principal.Subject,
		ClientID:  r.principal.ClientID,
		Action:    r.action.name,
		Outcome:   outcome,

		ResourceType: r.action.typ,
		ResourceID:   r.action.id,
		Query:        r.form.Encode(),
	}
	if addr, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		e.SourceIP = addr.Addr().Unmap()
	}
	if res != nil {
		e.Patients = res.about
		if res.record != nil {
			e.ResourceID, e.Version = res.record.ID, res.record.Version
		}
	}
	if e.ResourceType == "Patient" && e.ResourceID != "" {
		e.Patients = append(e.Patients, e.ResourceID)
	}
	return e
}

func (s *Server) write(w http.ResponseWriter, r *request, res *response) {
	h := w.Header()
	for k, v := range res.headers {
		h.Set(k, v)
	}
	if res.record != nil {
		h.Set("ETag", fmt.Sprintf(`W/"%d"`, res.record.Version))
		h.Set("Last-Modified", res.record.LastUpdated.UTC().Format(http.TimeFormat))
	}
	if res.body != nil {
		h.Set("Content-Type", "application/fhir+json; charset=utf-8")
	}
	w.WriteHeader(res.status)
	if _, err := w.Write(res.body); err != nil && res.body != nil {
		s.log.Info("response not delivered", "request", r.id, "error", err)
	}
}

// problem is an error that is safe to show to the caller.
type problem struct {
	status  int
	code    string // from the FHIR issue-type list
	message string
	issues  []fhir.Issue
}

func (p *problem) Error() string { return p.message }

var (
	errForbidden = &problem{http.StatusForbidden, "forbidden", "the access token does not allow this", nil}
	errInternal  = &problem{http.StatusInternalServerError, "exception", "something went wrong on the server", nil}
	errBusy      = &problem{http.StatusServiceUnavailable, "transient", "the server can't answer right now; try again shortly", nil}
)

// explain turns any error into one that is safe to show. Unexpected ones are only logged.
func (s *Server) explain(r *request, err error) *problem {
	var p *problem
	if errors.As(err, &p) {
		return p
	}
	switch {
	case errors.Is(err, store.ErrNoAccess):
		return errForbidden
	case errors.Is(err, store.ErrNotAllowed):
		return &problem{http.StatusForbidden, "forbidden", "your access is limited to certain patients, so you can only save records that belong to them", nil}
	case errors.Is(err, store.ErrNotFound): // ErrHidden too, so that nobody can tell the difference
		return &problem{http.StatusNotFound, "not-found", "there is no such record", nil}
	case errors.Is(err, store.ErrDeleted):
		return &problem{http.StatusGone, "deleted", "this record was deleted", nil}
	case errors.Is(err, store.ErrVersionConflict):
		return &problem{http.StatusPreconditionFailed, "conflict", "someone else changed this record; read it again first", nil}
	case errors.Is(err, store.ErrTooManyIncluded):
		return &problem{http.StatusBadRequest, "too-costly", "too many records to include; use a smaller _count, or search for them directly", nil}
	case errors.Is(err, store.ErrMissingReference):
		return &problem{http.StatusUnprocessableEntity, "not-found", "it refers to a Patient that does not exist here", nil}
	}
	var query *search.Error
	if errors.As(err, &query) {
		code := "invalid"
		if query.Unsupported {
			code = "not-supported"
		}
		return &problem{http.StatusBadRequest, code, query.Error(), nil}
	}
	s.log.Error("request failed", "request", r.id, "action", r.action.name, "error", err)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "57014":
			if r.action.name == "search" {
				return &problem{http.StatusServiceUnavailable, "too-costly", "this search takes too long; add more conditions", nil}
			}
			return errBusy
		case "40001", "40P01", "55P03", "57P01": // conflicts, timeouts and shutdown
			return errBusy
		}
	}
	var connect *pgconn.ConnectError
	if errors.As(err, &connect) || errors.Is(err, context.DeadlineExceeded) {
		return errBusy
	}
	return errInternal
}

func problemResponse(p *problem) *response {
	issue := func(text, path string) fhir.Object {
		o := fhir.Object{"severity": "error", "code": p.code, "diagnostics": text}
		if path != "" {
			o["expression"] = []any{path}
		}
		return o
	}
	issues := []any{}
	for _, i := range p.issues {
		issues = append(issues, issue(i.Path+" "+i.Message, i.Path))
	}
	if len(issues) == 0 {
		issues = append(issues, issue(p.message, ""))
	}
	body, _ := fhir.Marshal(fhir.Object{"resourceType": "OperationOutcome", "issue": issues})
	res := &response{status: p.status, body: body}
	if p == errBusy {
		res.headers = map[string]string{"Retry-After": "2"}
	}
	return res
}
