package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/store"
)

func (s *Server) create(r *request, tx *store.Tx) (*response, error) {
	record, err := tx.Create(r.Context(), r.action.typ, r.resource, fhir.LocalPatients(r.resource, r.base))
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
	if r.resource["id"] != r.action.id {
		return nil, &problem{http.StatusBadRequest, "invalid", "the id in the body must match the id in the address", nil}
	}
	record, created, err := tx.Update(r.Context(), r.action.typ, r.action.id, r.resource, fhir.LocalPatients(r.resource, r.base), want)
	if err != nil {
		return nil, err
	}
	return saved(r, record, created), nil
}

// saved answers a successful create or update.
func saved(r *request, record store.Record, created bool) *response {
	res := &response{status: http.StatusOK, body: record.Content, record: &record}
	if created {
		res.status = http.StatusCreated
		res.headers = map[string]string{
			"Location": fmt.Sprintf("%s/%s/%s/_history/%d", r.base, record.Type, record.ID, record.Version),
		}
	}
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
	record, err := tx.Delete(r.Context(), r.action.typ, r.action.id, want)
	if err != nil {
		return nil, err
	}
	return &response{status: http.StatusNoContent, record: &record}, nil
}

func (s *Server) read(r *request, tx *store.Tx) (*response, error) {
	record, err := tx.Read(r.Context(), r.action.typ, r.action.id)
	if err != nil {
		return nil, err
	}
	if n, ok := parseETag(r.Header.Get("If-None-Match")); ok && n == record.Version {
		return &response{status: http.StatusNotModified, record: &record}, nil
	}
	return &response{status: http.StatusOK, body: record.Content, record: &record}, nil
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
	return &response{status: http.StatusOK, body: record.Content, record: &record}, nil
}

const (
	defaultPage = 20
	maxPage     = 50
)

func (s *Server) history(r *request, tx *store.Tx) (*response, error) {
	query := r.URL.Query()
	for name := range query {
		if name != "_count" && name != "_before" && name != "_format" {
			return nil, &problem{http.StatusBadRequest, "not-supported", "history only supports _count", nil}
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
	records, total, err := tx.History(r.Context(), r.action.typ, r.action.id, before, int(count))
	if err != nil {
		return nil, err
	}

	self := fmt.Sprintf("%s/%s/%s", r.base, r.action.typ, r.action.id)
	entries := []any{}
	for _, v := range records {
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
			"fullUrl": self,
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
	link := func(relation string, before int64) fhir.Object {
		url := fmt.Sprintf("%s/_history?_count=%d", self, count)
		if before > 0 {
			url += fmt.Sprintf("&_before=%d", before)
		}
		return fhir.Object{"relation": relation, "url": url}
	}
	links := []any{link("self", before)}
	if n := len(records); n > 0 && records[n-1].Version > 1 {
		links = append(links, link("next", records[n-1].Version))
	}
	bundle := fhir.Object{"resourceType": "Bundle", "type": "history", "total": total, "link": links}
	if len(entries) > 0 {
		bundle["entry"] = entries
	}
	body, err := fhir.Marshal(bundle)
	return &response{status: http.StatusOK, body: body}, err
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

// readBody reads and checks the resource in a request.
func readBody(r *request) (fhir.Object, error) {
	b, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return nil, &problem{http.StatusRequestEntityTooLarge, "too-long", "the body is larger than 2 MB", nil}
	} else if err != nil {
		return nil, &problem{http.StatusBadRequest, "incomplete", "the body could not be read", nil}
	}
	o, err := fhir.Parse(b)
	if err != nil {
		return nil, &problem{http.StatusBadRequest, "structure", err.Error(), nil}
	}
	if issues := fhir.Validate(r.action.typ, o); len(issues) > 0 {
		return nil, &problem{http.StatusUnprocessableEntity, "invalid", "the resource is not valid", issues}
	}
	return o, nil
}
