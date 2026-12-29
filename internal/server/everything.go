package server

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openfmr/openfmr/internal/auth"
	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/store"
)

// everything answers GET Patient/{id}/$everything: all records of one patient.
// See https://hl7.org/fhir/R4/patient-operation-everything.html
func (s *Server) everything(r *request, tx *store.Tx) (*response, error) {
	form, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, badRequest("invalid", "the parameters could not be read")
	}
	r.form = form // for the audit
	q := store.EverythingQuery{Patient: r.action.id, Count: defaultPage}
	var wanted []string
	for name, values := range form {
		if name != "_type" && len(values) != 1 {
			return nil, badRequest("invalid", "give each parameter once")
		}
		switch name {
		case "_type":
			for _, typ := range strings.Split(strings.Join(values, ","), ",") {
				if !fhir.IsType(typ) {
					return nil, badRequest("invalid", "_type must list FHIR types, such as Patient,Observation")
				}
				if !r.mayList(typ) {
					return nil, errForbidden
				}
				wanted = append(wanted, typ)
			}
		case "_since":
			if q.Since, err = since(values[0]); err != nil {
				return nil, err
			}
		case "start", "end":
			when, err := search.ParseTime(values[0], r.principal.Tenant.Zone)
			if err != nil {
				return nil, badRequest("invalid", name+" must be a date, such as 2026-01-31")
			}
			if name == "start" {
				q.Start = when.Low
			} else {
				q.End = when.High
			}
		case "_count":
			n, err := number(values[0], defaultPage)
			if err != nil {
				return nil, err
			}
			q.Count = int(min(n, maxEverything))
		case "_cursor":
			q.Cursor = values[0]
		case "_format", "_pretty":
		default:
			return nil, badRequest("not-supported", "$everything only supports _type, _since, start, end and _count")
		}
	}
	leftOut := false
	all := wanted == nil
	if all {
		for _, typ := range fhir.Types {
			if r.mayList(typ) {
				wanted = append(wanted, typ)
			} else {
				leftOut = leftOut || search.BelongsToPatients(typ)
			}
		}
	}
	for _, typ := range wanted {
		if search.BelongsToPatients(typ) {
			q.Types = append(q.Types, typ)
		} else {
			q.Linked = append(q.Linked, typ)
		}
	}
	result, next, err := tx.Everything(r.Context(), q)
	if err != nil {
		return nil, err
	}
	address := func(cursor string) string {
		form := url.Values{}
		for name, values := range r.form {
			if name != "_cursor" {
				form[name] = values
			}
		}
		if cursor != "" {
			form.Set("_cursor", cursor)
		}
		link := r.base + "/Patient/" + q.Patient + "/$everything"
		if len(form) > 0 {
			link += "?" + form.Encode()
		}
		return link
	}
	links := []any{fhir.Object{"relation": "self", "url": address(q.Cursor)}}
	if next != "" {
		links = append(links, fhir.Object{"relation": "next", "url": address(next)})
	}
	entries, about := s.entries(r, result)
	if leftOut && q.Cursor == "" { // whoever reads this must not think that it is all
		entries = append(entries, fhir.Object{
			"resource": fhir.Object{"resourceType": "OperationOutcome", "issue": []any{fhir.Object{
				"severity": "warning", "code": "suppressed", "diagnostics": "this may not be everything: your token does not allow some types of records",
			}}},
			"search": fhir.Object{"mode": "outcome"},
		})
	}
	bundle := fhir.Object{"resourceType": "Bundle", "type": "searchset", "link": links}
	if len(entries) > 0 {
		bundle["entry"] = entries
	}
	body, err := fhir.Marshal(bundle)
	return &response{status: http.StatusOK, body: body, about: about}, err
}

const maxEverything = 100

// mayList reports whether the token allows to get records of a type without knowing their ids. The
// route has checked the permission to read this patient, who needs no searching.
func (r *request) mayList(typ string) bool {
	return typ == "Patient" || r.principal.Can(auth.Search, typ)
}

// since reads the parameter _since.
func since(s string) (time.Time, error) {
	// A "+" in an address means a space, and a careless client sends it in a time zone.
	t, err := time.Parse(time.RFC3339, strings.ReplaceAll(s, " ", "+"))
	if err != nil || t.Year() < 1 {
		return t, badRequest("invalid", "_since must be a time with a time zone, such as 2026-01-31T10:00:00Z")
	}
	return t, nil
}
