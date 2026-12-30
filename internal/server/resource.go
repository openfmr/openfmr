package server

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/openfmr/openfmr/internal/auth"
	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/store"
)

func (s *Server) create(r *request, tx *store.Tx) (*response, error) {
	if err := followsProfiles(r, tx); err != nil {
		return nil, err
	}
	if err := r.match(tx); err != nil {
		return nil, err
	}
	if r.condition != nil && r.condition.id != "" { // it exists already, so nothing is saved
		record, err := tx.Read(r.Context(), r.action.typ, r.condition.id)
		if err != nil {
			return nil, err
		}
		res := &response{status: http.StatusOK, body: record.Content, record: &record, about: s.about(r, record.Content),
			headers: map[string]string{"Location": location(r, record)}}
		return minimal(r, res), nil
	}
	record, err := tx.Create(r.Context(), r.action.typ, r.newID, r.document)
	if err != nil {
		return nil, err
	}
	return saved(r, record, true), nil
}

func (s *Server) update(r *request, tx *store.Tx) (*response, error) {
	want, err := ifMatch(r)
	if err != nil {
		return nil, err
	}
	if r.version != nil {
		want = r.version
	}
	if r.condition != nil && r.action.name == "update" {
		if err := r.match(tx); err != nil {
			return nil, err
		}
		given, _ := r.document.Object["id"].(string)
		if r.condition.id == "" && given == "" {
			if want != nil {
				return nil, store.ErrVersionConflict
			}
			if err := followsProfiles(r, tx); err != nil {
				return nil, err
			}
			record, err := tx.Create(r.Context(), r.action.typ, r.newID, r.document)
			if err != nil {
				return nil, err
			}
			return saved(r, record, true), nil
		}
		if r.action.id = cmp.Or(r.condition.id, given); given == "" {
			r.document.Object["id"] = r.action.id
		}
		if given != "" && given != r.action.id {
			return nil, badRequest("invalid", "the id in the body is not the id of the record that matches")
		}
	}
	if r.document.Object["id"] != r.action.id {
		return nil, &problem{http.StatusBadRequest, "invalid", "the id in the body must match the id in the address", nil}
	}
	if err := followsProfiles(r, tx); err != nil {
		return nil, err
	}
	record, created, err := tx.Update(r.Context(), r.action.typ, r.action.id, r.document, want)
	if err != nil {
		return nil, err
	}
	return saved(r, record, created), nil
}

// saved answers a successful create or update.
func saved(r *request, record store.Record, created bool) *response {
	res := &response{status: http.StatusOK, body: record.Content, record: &record, about: r.document.Patients}
	if created {
		res.status = http.StatusCreated
		res.headers = map[string]string{
			"Location": location(r, record),
		}
	}
	return minimal(r, res)
}

func location(r *request, record store.Record) string {
	return fmt.Sprintf("%s/%s/%s/_history/%d", r.base, record.Type, record.ID, record.Version)
}

func minimal(r *request, res *response) *response {
	if strings.Contains(r.Header.Get("Prefer"), "return=minimal") {
		res.body = nil
	}
	return res
}

func (s *Server) delete(r *request, tx *store.Tx) (*response, error) {
	want, err := ifMatch(r)
	if err != nil {
		return nil, err
	}
	if r.condition != nil {
		if err := r.match(tx); err != nil {
			return nil, err
		}
		if r.action.id = r.condition.id; r.action.id == "" { // nothing to delete, which is what the caller wants
			return &response{status: http.StatusNoContent}, nil
		}
	}
	before, err := tx.Read(r.Context(), r.action.typ, r.action.id)
	if err != nil && !errors.Is(err, store.ErrDeleted) && !errors.Is(err, store.ErrNotFound) {
		return nil, err // for the other two, Delete decides on the answer
	}
	record, err := tx.Delete(r.Context(), r.action.typ, r.action.id, want)
	if err != nil {
		return nil, err
	}
	return &response{status: http.StatusNoContent, record: &record, about: s.about(r, before.Content)}, nil
}

func (s *Server) read(r *request, tx *store.Tx) (*response, error) {
	record, err := tx.Read(r.Context(), r.action.typ, r.action.id)
	if err != nil {
		return nil, err
	}
	if n, ok := parseETag(r.Header.Get("If-None-Match")); ok && n == record.Version {
		return &response{status: http.StatusNotModified, record: &record}, nil
	}
	return &response{status: http.StatusOK, body: record.Content, record: &record, about: s.about(r, record.Content)}, nil
}

func (s *Server) readVersion(r *request, tx *store.Tx) (*response, error) {
	version, err := strconv.ParseInt(r.action.version, 10, 64)
	if err != nil || version < 1 || version > 1<<60 {
		return nil, store.ErrNotFound
	}
	record, err := tx.ReadVersion(r.Context(), r.action.typ, r.action.id, version)
	if err != nil {
		return nil, err
	}
	return &response{status: http.StatusOK, body: record.Content, record: &record, about: s.about(r, record.Content)}, nil
}

const (
	defaultPage = 20
	maxPage     = 50
)

func (s *Server) history(r *request, tx *store.Tx) (*response, error) {
	query := r.URL.Query()
	r.form = query // for the audit
	whole := r.action.name == "history-type"
	for name, values := range query {
		switch {
		case name == "_count" || name == "_since" || name == "_format" || name == "_pretty" || name == "_before" && !whole || name == "_cursor" && whole:
		default:
			return nil, badRequest("not-supported", "history only supports _count and _since")
		}
		if len(values) != 1 {
			return nil, badRequest("invalid", "give each parameter once")
		}
	}
	count, err := number(query.Get("_count"), defaultPage)
	if err != nil {
		return nil, err
	}
	count = min(count, maxPage)
	before, err := number(query.Get("_before"), 0)
	if err != nil {
		return nil, err
	}
	var from time.Time
	if query.Has("_since") {
		if from, err = since(query.Get("_since")); err != nil {
			return nil, err
		}
	}
	bundle := fhir.Object{"resourceType": "Bundle", "type": "history"}
	var records []store.Record
	next := url.Values{}
	if whole {
		// Counting them all could take long, so the answer has no total.
		var cursor string
		if records, cursor, err = tx.TypeHistory(r.Context(), r.action.typ, from, query.Get("_cursor"), int(count)); err != nil {
			return nil, err
		}
		if cursor != "" {
			next.Set("_cursor", cursor)
		}
	} else {
		var total int
		if records, total, err = tx.History(r.Context(), r.action.typ, r.action.id, from, before, int(count)+1); err != nil {
			return nil, err
		}
		bundle["total"] = total
		if len(records) > int(count) { // the extra one only shows whether there is a next page
			records = records[:count]
			next.Set("_before", strconv.FormatInt(records[count-1].Version, 10))
		}
	}

	entries := []any{}
	var about []string
	for _, v := range records {
		about = append(about, s.about(r, v.Content)...)
		if v.Type == "Patient" {
			about = append(about, v.ID)
		}
		request := fhir.Object{"method": v.Method, "url": v.Type + "/" + v.ID}
		if v.Method == "POST" {
			request["url"] = v.Type
		}
		status := "200"
		if v.Version == 1 {
			status = "201"
		} else if v.Deleted() {
			status = "204"
		}
		entry := fhir.Object{
			"fullUrl": r.base + "/" + v.Type + "/" + v.ID,
			"request": request,
			"response": fhir.Object{
				"status":       status,
				"etag":         fmt.Sprintf(`W/"%d"`, v.Version),
				"lastModified": v.LastUpdated.UTC().Format("2006-01-02T15:04:05.000Z07:00"),
			},
		}
		if !v.Deleted() {
			entry["resource"] = json.RawMessage(v.Content)
		}
		entries = append(entries, entry)
	}
	self := r.base + "/" + strings.TrimSuffix(r.action.typ+"/"+r.action.id, "/") + "/_history?"
	link := func(relation string, page url.Values) fhir.Object {
		page.Set("_count", strconv.FormatInt(count, 10))
		if query.Has("_since") {
			page.Set("_since", from.Format(time.RFC3339Nano))
		}
		return fhir.Object{"relation": relation, "url": self + page.Encode()}
	}
	this := url.Values{}
	for _, name := range []string{"_before", "_cursor"} {
		if query.Has(name) {
			this[name] = query[name]
		}
	}
	links := []any{link("self", this)}
	if len(next) > 0 {
		links = append(links, link("next", next))
	}
	bundle["link"] = links
	if len(entries) > 0 {
		bundle["entry"] = entries
	}
	body, err := fhir.Marshal(bundle)
	return &response{status: http.StatusOK, body: body, about: about}, err
}

// about returns the ids of the local patients that a resource refers to.
func (s *Server) about(r *request, content []byte) []string {
	o, err := fhir.Parse(content)
	if err != nil {
		return nil // a deletion has no content
	}
	return fhir.LocalPatients(o, r.base)
}

func number(s string, missing int64) (int64, error) {
	if s == "" {
		return missing, nil
	}
	n, err := strconv.ParseInt(s, 10, 32)
	if err != nil || n < 1 {
		return 0, &problem{http.StatusBadRequest, "invalid", "_count must be a whole number, 1 or more", nil}
	}
	return n, nil
}

// readRequest reads and checks everything the caller sent, before a transaction starts.
func readRequest(r *request) (err error) {
	if r.action.name == "search" {
		r.form, err = readForm(r)
		return err
	}
	if r.action.conditional || r.action.name == "create" {
		if err := r.readCondition(); err != nil {
			return err
		}
	}
	if r.action.name == "patch" {
		// The answer is the whole record, not only what the caller sent.
		if !r.principal.Can(auth.Read, r.action.typ) {
			return errForbidden
		}
		b, err := readBody(r)
		if err != nil {
			return err
		}
		if r.changes, err = fhir.ReadPatch(b); err != nil {
			return badRequest("structure", err.Error())
		}
		return nil
	}
	if r.Method != "POST" && r.Method != "PUT" {
		return nil
	}
	if r.action.name == "emergency-access" {
		return r.readEmergency()
	}
	if r.action.name == "validate" {
		return readValidate(r)
	}
	o, err := readObject(r)
	if err != nil {
		return err
	}
	document, issues := check(r, o)
	if len(issues) > 0 {
		return &problem{http.StatusUnprocessableEntity, "invalid", "the resource is not valid", issues}
	}
	r.document = document
	return nil
}

// check returns the resource ready to save, or what is wrong with it.
func check(r *request, o fhir.Object) (d store.Document, issues []fhir.Issue) {
	if issues = fhir.Validate(r.action.typ, o); len(issues) > 0 {
		return d, issues
	}
	d = store.Document{Object: o, Patients: fhir.LocalPatients(o, r.base), Base: r.base, Zone: r.principal.Tenant.Zone}
	d.Values, issues = search.Extract(r.action.typ, o, r.base, r.principal.Tenant.Zone)
	return d, issues
}

func readObject(r *request) (fhir.Object, error) {
	b, err := readBody(r)
	if err != nil {
		return nil, err
	}
	o, issues, err := r.parse(b)
	if err == nil && len(issues) > 0 {
		err = &problem{http.StatusUnprocessableEntity, "invalid", "the resource is not valid", issues}
	}
	return o, err
}

// parse reads a resource from JSON or XML. The issues are what is wrong with the XML itself.
func (r *request) parse(b []byte) (o fhir.Object, issues []fhir.Issue, err error) {
	if r.isXML() {
		o, issues, err = fhir.ParseXML(b)
	} else {
		o, err = fhir.Parse(b)
	}
	if err != nil {
		return nil, nil, &problem{http.StatusBadRequest, "structure", err.Error(), nil}
	}
	return o, issues, nil
}

var errTooLarge = &problem{http.StatusRequestEntityTooLarge, "too-long", "the body is larger than 2 MB", nil}

func readBody(r *request) ([]byte, error) {
	b, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return nil, errTooLarge
	} else if err != nil {
		return nil, &problem{http.StatusBadRequest, "incomplete", "the body could not be read", nil}
	}
	return b, nil
}
