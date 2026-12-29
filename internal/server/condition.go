package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/openfmr/openfmr/internal/auth"
	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/store"
)

// Requests that name a record by a search instead of an id, such as PUT Patient?identifier=1001.
// See https://hl7.org/fhir/R4/http.html#ccreate and the sections after it.

// condition is such a search, and what it found.
type condition struct {
	query *search.Query
	key   string // the same for the same conditions
	id    string // of the record; empty if there is none

	// In a transaction, the records were found before and the entries were linked with the answers.
	fixed bool
}

var (
	errManyMatches = &problem{http.StatusPreconditionFailed, "multiple-matches", "more than one record matches; give conditions that only one can meet", nil}
	errChanged     = &problem{http.StatusServiceUnavailable, "transient", "another request saved a matching record at the same time; send this again", nil}
)

// readCondition reads the search of a conditional request.
func (r *request) readCondition() error {
	if r.condition != nil {
		return nil
	}
	text := r.URL.RawQuery
	if r.action.name == "create" {
		if text = r.Header.Get("If-None-Exist"); text == "" {
			return nil
		}
		if _, after, ok := strings.Cut(text, "?"); ok { // some clients send Patient?identifier=1001
			text = after
		}
	}
	form, err := url.ParseQuery(text)
	if err != nil {
		return badRequest("invalid", "the search parameters could not be read")
	}
	if r.action.name != "create" {
		form.Del("_format")
		form.Del("_pretty")
	}
	r.condition, err = r.newCondition(r.action.typ, form)
	r.form = form // for the audit
	return err
}

func (r *request) newCondition(typ string, form url.Values) (*condition, error) {
	for name := range form {
		switch name {
		case "_count", "_sort", "_total", "_summary", "_cursor", "_include", "_revinclude", "_format", "_pretty":
			return nil, badRequest("not-supported", name+" can't be used to choose the record to change")
		}
	}
	set, err := r.searchSet()
	if err != nil {
		return nil, err
	}
	q, err := set.Parse(typ, form, r.base, r.principal.Tenant.Zone, time.Now())
	if err != nil {
		return nil, err
	}
	if len(q.Clauses) == 0 { // it would mean any record
		return nil, badRequest("required", "say which record you mean with at least one search parameter, such as identifier")
	}
	// Whether a record was found says something about it, and it may be part of the answer.
	for _, t := range append(q.LinkedTypes(), typ) {
		if !r.principal.Can(auth.Search, t) {
			return nil, &problem{http.StatusForbidden, "forbidden", "this request searches for " + t + " records, which your token does not allow", nil}
		}
	}
	q.Count = 2 // enough to know that there is more than one
	return &condition{query: q, key: typ + "?" + form.Encode()}, nil
}

// find looks for the record, among those that the caller may see.
func (c *condition) find(ctx context.Context, tx *store.Tx) (string, error) {
	found, err := tx.Search(ctx, c.query)
	switch {
	case err != nil:
		return "", err
	case len(found.Matches) > 1:
		return "", errManyMatches
	case len(found.Matches) == 1:
		return found.Matches[0].ID, nil
	}
	return "", nil
}

// match finds the record that a request is about, if it was given by a search. Requests with the same
// conditions wait for each other here, so that two of them can't both create the record.
func (r *request) match(tx *store.Tx) error {
	c := r.condition
	if c == nil || c.fixed {
		return nil
	}
	if err := tx.LockCondition(r.Context(), c.key); err != nil {
		return err
	}
	id, err := c.find(r.Context(), tx)
	c.id = id
	return err
}

// sameConditions makes sure that the records which entries were linked with are still the right ones.
// It must run before any entry does, because entries may change what the searches find.
func sameConditions(ctx context.Context, tx *store.Tx, entries []*bundleEntry) error {
	var list []*condition
	for _, e := range entries {
		if c := e.request.condition; c != nil {
			list = append(list, c)
		}
	}
	// In one order, so that two transactions don't wait for each other for ever.
	slices.SortFunc(list, func(a, b *condition) int { return strings.Compare(a.key, b.key) })
	for _, c := range list {
		if err := tx.LockCondition(ctx, c.key); err != nil {
			return err
		}
	}
	for _, c := range list {
		if id, err := c.find(ctx, tx); err != nil {
			return err
		} else if id != c.id {
			return errChanged
		}
	}
	return nil
}

// Patching. The new record is made and checked before the transaction that saves it, and only saved
// if nobody changed the old one meanwhile.
func (s *Server) patch(r *request) *response {
	want, err := ifMatch(r)
	if err != nil {
		return s.fail(r, err)
	}
	for try := 1; ; try++ {
		var before store.Record
		err := s.store.InTenant(r.Context(), r.principal.Tenant, r.principal.Caller(), func(tx *store.Tx) (err error) {
			if r.condition != nil {
				if r.action.id, err = r.condition.find(r.Context(), tx); err != nil {
					return err
				} else if r.action.id == "" {
					return store.ErrNotFound
				}
			}
			before, err = tx.Read(r.Context(), r.action.typ, r.action.id)
			return err
		})
		if err != nil {
			return s.fail(r, err)
		}
		if want != nil && *want != before.Version {
			return s.fail(r, store.ErrVersionConflict)
		}
		if err := r.applyPatch(before.Content); err != nil {
			return s.fail(r, err)
		}
		r.version = &before.Version
		res, err := s.try(r)
		if err == nil {
			return res
		}
		if want != nil || try == 5 || !errors.Is(err, store.ErrVersionConflict) {
			return s.fail(r, err)
		}
	}
}

func (r *request) applyPatch(content []byte) error {
	o, err := fhir.Parse(content)
	if err != nil {
		return err
	}
	if o, err = r.changes.Apply(o); err != nil {
		return &problem{http.StatusUnprocessableEntity, "processing", err.Error(), nil}
	}
	if o["id"] != r.action.id || o["resourceType"] != r.action.typ {
		return &problem{http.StatusUnprocessableEntity, "invalid", "a patch can't change the id or the type of a record", nil}
	}
	b, err := fhir.Marshal(o)
	if err != nil {
		return err
	}
	if len(b) > maxBody {
		return errTooLarge
	}
	if o, err = fhir.Parse(b); err != nil { // the same limits as for a record that is sent
		return &problem{http.StatusUnprocessableEntity, "structure", err.Error(), nil}
	}
	document, issues := check(r, o)
	if len(issues) > 0 {
		return &problem{http.StatusUnprocessableEntity, "invalid", "the changed resource is not valid", issues}
	}
	r.document = document
	r.document.Patch = true
	return nil
}
