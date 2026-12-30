package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/openfmr/openfmr/internal/auth"
	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/store"
)

// readForm returns the search parameters from the address and, for POST, from the body.
// Clients can use POST to keep patient details out of web addresses, which are often logged.
func readForm(r *request) (url.Values, error) {
	invalid := &problem{http.StatusBadRequest, "invalid", "the search parameters could not be read", nil}
	form, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, invalid
	}
	if r.Method != "POST" {
		return form, nil
	}
	b, err := readBody(r)
	if err != nil {
		return nil, err
	}
	more, err := url.ParseQuery(string(b))
	if err != nil {
		return nil, invalid
	}
	for name, values := range more {
		form[name] = append(form[name], values...)
	}
	r.form = form
	if _, ok := r.wants(); !ok {
		return nil, errFormat
	}
	return form, nil
}

func (s *Server) search(r *request, tx *store.Tx) (*response, error) {
	q, err := tx.SearchSet().Parse(r.action.typ, r.form, r.base, r.principal.Tenant.Zone, time.Now())
	if err != nil {
		return nil, err
	}
	// A condition on a linked record tells the caller something about that record.
	for _, typ := range q.LinkedTypes() {
		if !r.principal.Can(auth.Search, typ) {
			return nil, &problem{http.StatusForbidden, "forbidden", "this search looks at " + typ +
				" records, which your token does not allow; name one type, such as subject:Patient.name", nil}
		}
	}
	// Included records need the same permission as searching for them directly.
	for _, i := range q.Includes {
		for _, typ := range i.Types() {
			if !r.principal.Can(auth.Search, typ) {
				return nil, &problem{http.StatusForbidden, "forbidden", "_include or _revinclude could add " + typ +
					" records, which your token does not allow; name one type, such as Observation:subject:Patient", nil}
			}
		}
	}
	result, err := tx.Search(r.Context(), q)
	if err != nil {
		return nil, err
	}

	address := r.base + "/" + q.Type + "?"
	links := []any{fhir.Object{"relation": "self", "url": address + q.Link(nil)}}
	if result.Next != nil {
		links = append(links, fhir.Object{"relation": "next", "url": address + q.Link(result.Next)})
	}
	bundle := fhir.Object{"resourceType": "Bundle", "type": "searchset", "link": links}
	if result.Total != nil {
		bundle["total"] = *result.Total
	}
	entries, about := s.entries(r, result)
	if len(entries) > 0 {
		bundle["entry"] = entries
	}
	body, err := fhir.Marshal(bundle)
	return &response{status: http.StatusOK, body: body, about: about}, err
}

// entries returns what was found as entries of a Bundle, and the ids of the patients it is about.
func (s *Server) entries(r *request, result *store.Result) (entries []any, about []string) {
	add := func(list []store.Found, mode string) {
		for _, f := range list {
			entries = append(entries, fhir.Object{
				"fullUrl":  r.base + "/" + f.Type + "/" + f.ID,
				"resource": json.RawMessage(f.Content),
				"search":   fhir.Object{"mode": mode},
			})
			if f.Type == "Patient" {
				about = append(about, f.ID)
			}
			about = append(about, s.about(r, f.Content)...)
		}
	}
	add(result.Matches, "match")
	add(result.Included, "include")
	return entries, about
}
