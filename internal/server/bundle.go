package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/store"
)

// Several requests in one, sent as a Bundle to the FHIR address itself.
// In a transaction all of them succeed or nothing is saved. In a batch each one stands alone.
// See https://hl7.org/fhir/R4/http.html#transaction

const (
	maxEntries      = 500
	maxBundleAnswer = 32 << 20 // reading and searching can return far more than was sent
)

// bundleEntry is one of the requests.
type bundleEntry struct {
	fullURL  string
	resource fhir.Object
	request  *request
}

// bundle answers a transaction or batch.
func (s *Server) bundle(r *request) *response {
	r.action = action{name: "transaction"}
	err := checkFormat(r)
	var entries []*bundleEntry
	if err == nil {
		entries, err = readBundle(r)
	}
	if err != nil {
		return s.fail(r, err)
	}
	if r.action.name == "batch" {
		return s.batch(r, entries)
	}
	return s.transaction(r, entries)
}

// readBundle reads the requests in a Bundle. It checks the Bundle, but not yet the resources in it.
func readBundle(r *request) ([]*bundleEntry, error) {
	o, err := readObject(r)
	if err != nil {
		return nil, err
	}
	if o["resourceType"] != "Bundle" || o["type"] != "transaction" && o["type"] != "batch" {
		return nil, badRequest("invalid", "send a Bundle of type transaction or batch to this address")
	}
	r.action.name = o["type"].(string)
	list, _ := o["entry"].([]any)
	if len(list) > maxEntries {
		return nil, &problem{http.StatusRequestEntityTooLarge, "too-costly", fmt.Sprintf("a Bundle may have at most %d entries", maxEntries), nil}
	}

	// The resources are checked later, one by one, so that a batch can accept some of them.
	entries := make([]*bundleEntry, len(list))
	for i, item := range list {
		item, _ := item.(fhir.Object)
		resource, given := item["resource"]
		entries[i] = &bundleEntry{}
		if entries[i].resource, _ = resource.(fhir.Object); given && entries[i].resource == nil {
			return nil, badRequest("structure", fmt.Sprintf("Bundle.entry[%d].resource must be an object", i))
		}
		delete(item, "resource")
	}
	if issues := fhir.Validate("Bundle", o); len(issues) > 0 {
		return nil, &problem{http.StatusBadRequest, "invalid", "the Bundle is not valid", issues}
	}
	for i, item := range list {
		item := item.(fhir.Object)
		e := entries[i]
		e.fullURL, _ = item["fullUrl"].(string)
		q, _ := item["request"].(fhir.Object)
		if q == nil {
			return nil, badRequest("required", fmt.Sprintf("Bundle.entry[%d].request is required", i))
		}
		if e.request, err = r.entry(q); err != nil {
			return nil, at(i, err)
		}
	}
	return entries, nil
}

// entry returns the request that an entry describes, as if it had been sent alone.
func (r *request) entry(q fhir.Object) (*request, error) {
	text := func(name string) string { s, _ := q[name].(string); return s }
	if text("ifModifiedSince") != "" {
		return nil, badRequest("not-supported", "ifModifiedSince is not supported yet")
	}
	address, err := url.Parse(strings.TrimPrefix(text("url"), r.base+"/"))
	if err != nil || address.IsAbs() || address.Host != "" || address.Fragment != "" || strings.HasPrefix(address.Path, "/") {
		return nil, badRequest("invalid", "request.url must be relative to the FHIR address, such as Patient/123")
	}
	header := http.Header{"Content-Type": {"application/fhir+json"}}
	for name, value := range map[string]string{
		"If-Match": text("ifMatch"), "If-None-Match": text("ifNoneMatch"), "If-None-Exist": text("ifNoneExist"), "Prefer": r.Header.Get("Prefer"),
	} {
		if value != "" {
			header.Set(name, value)
		}
	}
	hr := (&http.Request{Method: text("method"), URL: address, Header: header, RemoteAddr: r.RemoteAddr, Body: http.NoBody}).WithContext(r.Context())
	hr.SetPathValue("rest", address.Path)
	return &request{Request: hr, id: r.id, base: r.base, principal: r.principal, searchSet: r.searchSet}, nil
}

// prepare finds out what the entry wants to do, and checks the permission and the resource.
func (e *bundleEntry) prepare() (err error) {
	r := e.request
	err = r.permit()
	if r.action.bulk {
		return badRequest("not-supported", "exports and imports can't be part of a Bundle")
	} else if r.action.name == "emergency-access" {
		return badRequest("not-supported", emergencyName+" can't be part of a Bundle; send it first")
	} else if r.Method == "PATCH" {
		return badRequest("not-supported", "PATCH can't be part of a Bundle yet")
	} else if err != nil {
		return err
	}
	if writes := r.Method == "POST" || r.Method == "PUT"; writes != (e.resource != nil) {
		return badRequest("invalid", "POST and PUT need a resource, and other methods can't have one")
	}
	if e.resource != nil {
		b, err := fhir.Marshal(e.resource)
		if err != nil {
			return err
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
	}
	return readRequest(r)
}

func (s *Server) batch(r *request, entries []*bundleEntry) *response {
	if err := s.store.Audit(r.Context(), r.principal.Tenant, auditEntry(r, "success", nil)); err != nil {
		return s.fail(r, err)
	}
	answers := make([]*response, len(entries))
	size := 0
	for i, e := range entries {
		switch err := r.Context().Err(); {
		case err != nil: // the caller has gone
			return problemResponse(errBusy)
		case size > maxBundleAnswer:
			answers[i] = s.fail(e.request, errAnswerTooLarge)
		default:
			if err := e.prepare(); err != nil {
				answers[i] = s.fail(e.request, err)
			} else {
				answers[i] = s.run(e.request)
			}
		}
		size += len(answers[i].body)
	}
	return bundleAnswer(r, answers)
}

var errAnswerTooLarge = &problem{http.StatusBadRequest, "too-costly", "the answer would be too large; ask for less in one Bundle", nil}

func (s *Server) transaction(r *request, entries []*bundleEntry) *response {
	links, i, err := s.findConditions(r, entries)
	if err != nil && i >= 0 {
		return s.failAt(i, entries[i].request, err)
	} else if err != nil {
		return s.fail(r, err)
	}
	if err := linkEntries(entries, links); err != nil {
		return s.fail(r, err)
	}
	for i, e := range entries {
		if err := e.prepare(); err != nil {
			return s.failAt(i, e.request, err)
		}
	}
	requests := make([]*request, len(entries))
	for i, e := range entries {
		requests[i] = e.request
	}
	if err := s.askAboutCodes(r, requests...); err != nil {
		return s.fail(r, err)
	}
	answers := make([]*response, len(entries))
	size, failed := 0, -1
	err = s.store.InTenant(r.Context(), r.principal.Tenant, r.principal.Caller(), func(tx *store.Tx) error {
		if err := tx.Audit(r.Context(), auditEntry(r, "success", nil)); err != nil {
			return err
		}
		if err := sameConditions(r.Context(), tx, entries); err != nil {
			return err
		}
		for _, i := range order(entries, r.base) {
			failed = i
			e := entries[i].request
			res, err := e.action.run(s, e, tx)
			if err != nil {
				return err
			}
			if size += len(res.body); size > maxBundleAnswer {
				return errAnswerTooLarge
			}
			if err := tx.Audit(r.Context(), auditEntry(e, "success", res)); err != nil {
				return err
			}
			answers[i] = res
		}
		failed = -1
		return nil
	})
	if err != nil && failed >= 0 {
		return s.failAt(failed, entries[failed].request, err)
	} else if err != nil {
		return s.fail(r, err)
	}
	return bundleAnswer(r, answers)
}

// findConditions finds the records that entries name by a search, and those in references such as
// Patient?identifier=1001. It returns the addresses of the latter. All searches see the data from
// before the transaction, as FHIR wants it. An error is about entry i, unless that is negative.
func (s *Server) findConditions(r *request, entries []*bundleEntry) (links map[string]string, i int, err error) {
	links = map[string]string{}
	type link struct {
		entry int
		*condition
	}
	waiting := map[string]link{}
	keys := map[string]bool{}
	some := false
	for i, e := range entries {
		q := e.request
		if q.action, err = route(q); err != nil {
			return nil, i, err // prepare would say the same
		}
		if q.action.conditional || q.action.name == "create" {
			if err := q.readCondition(); err != nil {
				return nil, i, err
			}
		}
		if c := q.condition; c != nil {
			some = true
			if keys[c.key] {
				return nil, i, badRequest("invalid", "two entries have the same conditions, so they are about the same record")
			}
			keys[c.key] = true
		}
		typ, _ := e.resource["resourceType"].(string)
		fhir.ReplaceAddresses(typ, e.resource, func(address string, reference bool) string {
			target, query, ok := strings.Cut(strings.TrimPrefix(address, r.base+"/"), "?")
			if !reference || !ok || !fhir.IsType(target) || err != nil || waiting[address].condition != nil {
				return address
			}
			var c *condition
			form, bad := url.ParseQuery(query)
			if bad != nil {
				err = badRequest("invalid", "a reference has search parameters that could not be read")
			} else if c, err = q.newCondition(target, form); err == nil {
				waiting[address] = link{i, c}
			}
			return address
		})
		if err != nil {
			return nil, i, err
		}
		if len(waiting) > maxEntries {
			return nil, i, badRequest("too-costly", fmt.Sprintf("at most %d different references may be searches", maxEntries))
		}
	}
	if !some && len(waiting) == 0 {
		return links, -1, nil
	}
	i = -1
	ctx, cancel := context.WithTimeout(r.Context(), store.MaxSearchTime)
	defer cancel()
	err = s.store.InTenant(ctx, r.principal.Tenant, r.principal.Caller(), func(tx *store.Tx) (err error) {
		for n, e := range entries {
			if c := e.request.condition; c != nil {
				i = n
				if c.id, err = c.find(ctx, tx); err != nil {
					return err
				}
				c.fixed = true
			}
		}
		for address, l := range waiting {
			i = l.entry
			id, err := l.find(ctx, tx)
			if err != nil {
				return err
			}
			if id == "" {
				return &problem{http.StatusPreconditionFailed, "not-found", "a reference is a search that finds no record", nil}
			}
			links[address] = l.query.Type + "/" + id
		}
		return nil
	})
	return links, i, err
}

// linkEntries chooses the ids of new resources, and puts them into every reference that uses the
// temporary address of an entry, such as urn:uuid:.... addresses has what is known already, from the
// address in the Bundle to the one on this server.
func linkEntries(entries []*bundleEntry, addresses map[string]string) error {
	seen := map[string]bool{}
	for i, e := range entries {
		typ, id, _ := strings.Cut(e.request.PathValue("rest"), "/")
		condition := e.request.condition
		if condition != nil {
			id = condition.id
			if given, _ := e.resource["id"].(string); id == "" && e.request.Method == "PUT" {
				id = given
			}
		}
		switch {
		case condition != nil && id == "" && e.request.Method == "DELETE":
			continue // nothing to delete
		case e.request.Method == "POST" && id != "" && condition == nil:
			continue // an operation
		case e.request.Method == "POST" && id != "":
			// It exists, so nothing is saved. Other entries refer to the one that was found.
			if e.fullURL != "" {
				addresses[e.fullURL] = typ + "/" + id
			}
			continue
		case id == "":
			id = store.NewID()
			e.request.newID = id
		}
		switch e.request.Method {
		case "POST":
		case "PUT", "DELETE":
			if seen[typ+"/"+id] {
				return at(i, badRequest("invalid", "a transaction can change each record only once"))
			}
			seen[typ+"/"+id] = true
		default:
			continue
		}
		if e.fullURL != "" && e.request.Method != "DELETE" {
			addresses[e.fullURL] = typ + "/" + id
		}
	}
	for i, e := range entries {
		if e.resource == nil {
			continue
		}
		typ, _ := e.resource["resourceType"].(string)
		// Patient/1 means a neighbour of this entry when the Bundle was copied from another server.
		folder := ""
		if parts := strings.Split(e.fullURL, "/"); len(parts) > 4 && strings.Contains(e.fullURL, "://") {
			folder = strings.Join(parts[:len(parts)-2], "/") + "/"
		}
		missing := false
		fhir.ReplaceAddresses(typ, e.resource, func(s string, reference bool) string {
			if to, ok := addresses[s]; ok {
				return to
			}
			if !reference {
				return s
			}
			if to, ok := addresses[folder+s]; ok && folder != "" {
				return to
			}
			missing = missing || strings.HasPrefix(s, "urn:uuid:") || strings.HasPrefix(s, "urn:oid:")
			return s
		})
		if missing {
			return at(i, badRequest("not-found", "it refers to an entry that is not in this Bundle"))
		}
	}
	return nil
}

// order returns the entries in the order to run them: deletions, then changes, then reading, as
// FHIR wants it. Patients are saved before the records that refer to them. Otherwise records go by
// type and id, so that two transactions changing the same ones wait for each other in the same order.
func order(entries []*bundleEntry, base string) []int {
	var deletes, patients, changes, reads []int
	waiting := map[string]bool{}
	for i, e := range entries {
		switch a := e.request.action; a.name {
		case "delete":
			deletes = append(deletes, i)
		case "create", "update":
			if a.typ == "Patient" {
				patients = append(patients, i)
				waiting[e.request.patientID()] = true
			} else {
				changes = append(changes, i)
			}
		default:
			reads = append(reads, i)
		}
	}
	for _, list := range [][]int{deletes, patients, changes} {
		slices.SortStableFunc(list, func(a, b int) int {
			x, y := entries[a].request.action, entries[b].request.action
			return cmp.Or(strings.Compare(x.typ, y.typ), strings.Compare(x.id, y.id))
		})
	}
	sorted := deletes
	for len(patients) > 0 {
		before := len(patients)
		patients = slices.DeleteFunc(patients, func(i int) bool {
			r := entries[i].request
			for _, id := range r.document.Patients {
				if id != r.patientID() && waiting[id] {
					return false
				}
			}
			delete(waiting, r.patientID())
			sorted = append(sorted, i)
			return true
		})
		if len(patients) == before { // they refer to each other; saving them finds out whether that is a problem
			sorted = append(sorted, patients...)
			break
		}
	}
	return slices.Concat(sorted, changes, reads)
}

func (r *request) patientID() string {
	if r.newID != "" {
		return r.newID
	}
	return r.action.id
}

func bundleAnswer(r *request, answers []*response) *response {
	list := []any{}
	for _, res := range answers {
		answer := fhir.Object{"status": strconv.Itoa(res.status)}
		entry := fhir.Object{"response": answer}
		if to := res.headers["Location"]; to != "" {
			answer["location"] = to
		}
		if res.record != nil {
			answer["etag"] = fmt.Sprintf(`W/"%d"`, res.record.Version)
			answer["lastModified"] = res.record.LastUpdated.UTC().Format("2006-01-02T15:04:05.000Z07:00")
		}
		if res.body != nil {
			if res.status >= 400 {
				answer["outcome"] = json.RawMessage(res.body)
			} else {
				entry["resource"] = json.RawMessage(res.body)
				if res.record != nil {
					entry["fullUrl"] = r.base + "/" + res.record.Type + "/" + res.record.ID
				}
			}
		}
		list = append(list, entry)
	}
	bundle := fhir.Object{"resourceType": "Bundle", "type": r.action.name + "-response"}
	if len(list) > 0 {
		bundle["entry"] = list
	}
	body, err := fhir.Marshal(bundle)
	if err != nil {
		return problemResponse(errInternal)
	}
	return &response{status: http.StatusOK, body: body}
}

// at says in which entry a problem is.
func at(i int, err error) error {
	var p *problem
	if !errors.As(err, &p) || p == errBusy || p == errInternal {
		return err
	}
	entry := fmt.Sprintf("Bundle.entry[%d]", i)
	moved := &problem{p.status, p.code, p.message, nil}
	for _, issue := range p.issues {
		_, rest, inside := strings.Cut(issue.Path, ".")
		issue.Path = entry + ".resource"
		if inside {
			issue.Path += "." + rest
		}
		moved.issues = append(moved.issues, issue)
	}
	if len(p.issues) == 0 {
		moved.issues = []fhir.Issue{{Path: entry, Message: p.message}}
	}
	return moved
}

// failAt answers a transaction that failed because of one entry.
func (s *Server) failAt(i int, r *request, err error) *response {
	p := s.explain(r, err)
	if res := s.auditFailure(r, err, p); res != nil {
		return res
	}
	var moved *problem
	errors.As(at(i, p), &moved)
	return problemResponse(moved)
}

// fail answers a request that was refused or failed, after saving that in the audit.
func (s *Server) fail(r *request, err error) *response {
	p := s.explain(r, err)
	if res := s.auditFailure(r, err, p); res != nil {
		return res
	}
	return problemResponse(p)
}

// auditFailure returns nil, or the answer to give instead when the audit record can't be saved.
func (s *Server) auditFailure(r *request, err error, p *problem) *response {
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
	return nil
}
