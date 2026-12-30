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
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/openfmr/openfmr/internal/auth"
	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/store"
	"github.com/openfmr/openfmr/internal/terminology"
)

const maxBody = 2 << 20 // 2 MiB

// Server handles requests for every tenant.
type Server struct {
	store     *store.Store
	auth      *auth.Authenticator
	log       *slog.Logger
	publicURL string // how clients reach the server, with no slash at the end
	version   string

	// Terminology answers questions about codes. nil means that such codes are not checked.
	Terminology *terminology.Client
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
	mux.HandleFunc("/{tenant}/fhir", s.serveFHIR) // for a Bundle; without this, clients would be sent to the address with a slash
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
	searchSet func() (*search.Set, error) // what the tenant can search by, read at most once
	action    action
	document  store.Document   // the checked body of a create or update
	form      url.Values       // the parameters of a search
	condition *condition       // how to find the record, if not by its id
	changes   fhir.Patch       // the body of a patch
	version   *int64           // the version that a patch was made for
	emergency *store.Emergency // what an emergency access is for
	newID     string           // the id for a create in a transaction, where other entries refer to it

	validation validation       // what $validate works on
	terms      fhir.Terminology // answers about codes, or nil
}

// action is what the caller wants to do. It decides the permission and is written to the audit record.
type action struct {
	name        string
	permission  auth.Permission
	typ, id     string // the resource type and id in the address
	version     string // the version in the address
	conditional bool   // the record is given by a search in the address
	run         func(*Server, *request, *store.Tx) (*response, error)

	bulk   bool // it concerns many types, so it checks the permission for each of them itself
	stream func(*Server, http.ResponseWriter, *request) *response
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
	r.searchSet = sync.OnceValues(func() (*search.Set, error) { return s.store.SearchSet(r.Context(), r.principal.Tenant) })
	h := w.Header()
	h.Set("X-Request-Id", r.id)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	defer func() {
		if p := recover(); p != nil {
			if p == http.ErrAbortHandler { // a file broke off, and the caller has to notice
				panic(p)
			}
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
	if res := s.handle(w, r); res != nil {
		s.write(w, r, res)
	}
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

// handle runs an identified caller's request and makes sure it is audited. It returns nil if the
// answer is already sent.
func (s *Server) handle(w http.ResponseWriter, r *request) *response {
	if r.Method == "POST" && r.PathValue("rest") == "" {
		return s.bundle(r)
	}
	err := r.permit()
	if err == nil && r.action.stream != nil {
		return r.action.stream(s, w, r)
	}
	if err == nil {
		// Before the transaction, so that a slow client can't hold a database connection.
		err = readRequest(r)
	}
	if err != nil {
		return s.fail(r, err)
	}
	if r.action.name == "patch" {
		return s.patch(r)
	}
	return s.run(r)
}

// permit works out what the request wants to do, and whether the token and format allow it.
func (r *request) permit() (err error) {
	if r.action, err = route(r); err != nil {
		return err
	}
	if !r.action.bulk && !r.principal.Can(r.action.permission, r.action.typ) {
		return errForbidden
	}
	return checkFormat(r)
}

// run does what a checked request asks for, in a transaction of its own.
func (s *Server) run(r *request) *response {
	res, err := s.try(r)
	if err != nil {
		return s.fail(r, err)
	}
	return res
}

// try is run without answering a failure, which the caller must do with fail.
func (s *Server) try(r *request) (res *response, err error) {
	if err := s.askAboutCodes(r, r); err != nil {
		return nil, err
	}
	err = s.store.InTenant(r.Context(), r.principal.Tenant, r.principal.Caller(), func(tx *store.Tx) (err error) {
		if res, err = r.action.run(s, r, tx); err != nil {
			return err
		}
		// Same transaction: if the audit record can't be saved, the change isn't either.
		return tx.Audit(r.Context(), auditEntry(r, "success", res))
	})
	return res, err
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
	// Everything is JSON until here, so that no check or audit depends on the format.
	if xml, _ := r.wants(); xml && res.body != nil && res.headers["Content-Type"] == "" {
		if body, err := asXML(res.body); err == nil {
			res.body = body
			h.Set("Content-Type", "application/fhir+xml; charset=utf-8")
		} else {
			if !errors.Is(err, fhir.ErrNotXML) {
				s.log.Error("could not write XML", "request", r.id, "error", err)
			}
			res = problemResponse(errNotXML)
		}
	}
	for k, v := range res.headers {
		h.Set(k, v)
	}
	if res.record != nil {
		h.Set("ETag", fmt.Sprintf(`W/"%d"`, res.record.Version))
		h.Set("Last-Modified", res.record.LastUpdated.UTC().Format(http.TimeFormat))
	}
	if res.body != nil && h.Get("Content-Type") == "" {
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
	case errors.Is(err, store.ErrTooManyExports):
		return &problem{http.StatusTooManyRequests, "throttled", "you have too many exports; delete one that you don't need any more", nil}
	case errors.Is(err, store.ErrExportChanged):
		return &problem{http.StatusConflict, "conflict", "your access changed since this export was started; start a new one", nil}
	case errors.Is(err, store.ErrMissingReference):
		return &problem{http.StatusUnprocessableEntity, "not-found", "it refers to a Patient that does not exist here", nil}
	}
	var unreadable *store.InvalidError
	if errors.As(err, &unreadable) {
		return &problem{http.StatusUnprocessableEntity, "invalid", "a search parameter from a package can't use a value in this record", unreadable.Issues}
	}
	switch {
	case errors.Is(err, store.ErrNoEmergency):
		return &problem{http.StatusForbidden, "forbidden", "you are in no team that may use emergency access, or you reach every patient already", nil}
	case errors.Is(err, store.ErrTooManyEmergencies):
		return &problem{http.StatusTooManyRequests, "throttled", "you have asked for too many patients today; somebody who manages access can add them to your team", nil}
	case errors.Is(err, store.ErrManyPatients):
		return &problem{http.StatusPreconditionFailed, "multiple-matches", "more than one patient has this identifier; add its system, or use the id of the patient", nil}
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
	var connect *pgconn.ConnectError
	if errors.As(err, &connect) {
		return errBusy
	}
	var pgErr *pgconn.PgError
	isPgErr := errors.As(err, &pgErr)
	if (r.action.name == "search" || r.condition != nil) && (isPgErr && pgErr.Code == "57014" || errors.Is(err, context.DeadlineExceeded)) {
		return &problem{http.StatusServiceUnavailable, "too-costly", "this search takes too long; add more conditions", nil}
	}
	if (r.action.name == "history-type" || r.action.name == "everything") && (isPgErr && pgErr.Code == "57014" || errors.Is(err, context.DeadlineExceeded)) {
		return &problem{http.StatusServiceUnavailable, "too-costly", "this takes too long; ask for less with _since", nil}
	}
	if isPgErr {
		switch pgErr.Code {
		case "57014":
			if r.action.name == "export-start" {
				return &problem{http.StatusServiceUnavailable, "too-costly", "this export takes too long; ask for fewer types with _type", nil}
			}
			return errBusy
		case "40001", "40P01", "55P03", "57P01": // conflicts, timeouts and shutdown
			return errBusy
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errBusy
	}
	return errInternal
}

// problemCodes is the system of the codes in [fhir.Code].
const problemCodes = "https://openfmr.org/problem-codes"

// describe adds what a program can use to tell problems apart. The text for people can change.
func describe(issue fhir.Object, i fhir.Issue) {
	if i.Code == "" {
		return
	}
	details := fhir.Object{"coding": []any{fhir.Object{"system": problemCodes, "code": string(i.Code)}}}
	if i.Rule != "" {
		details["text"] = i.Rule
	}
	issue["details"] = details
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
		one := issue(i.Path+" "+i.Message, i.Path)
		describe(one, i)
		issues = append(issues, one)
	}
	if len(issues) == 0 {
		issues = append(issues, issue(p.message, ""))
	}
	body, _ := fhir.Marshal(fhir.Object{"resourceType": "OperationOutcome", "issue": issues})
	res := &response{status: p.status, body: body}
	if p == errBusy || p == errChanged {
		res.headers = map[string]string{"Retry-After": "2"}
	}
	return res
}
