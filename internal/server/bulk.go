package server

import (
	"bufio"
	"bytes"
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

	"github.com/openfmr/openfmr/internal/auth"
	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/store"
)

// Many records at once, as files with one record on each line.
// Exports follow https://hl7.org/fhir/uv/bulkdata/export.html. FHIR has no standard for imports.

const ndjson = "application/fhir+ndjson"

// routeBulk recognises the addresses of exports and imports. done is false for any other.
func routeBulk(method string, parts []string, a *action) (done bool, err error) {
	wants := func(m string, found action) (bool, error) {
		if method != m {
			return true, &problem{http.StatusMethodNotAllowed, "not-supported", "this address needs " + m, nil}
		}
		found.bulk = true
		*a = found
		return true, nil
	}
	switch address := strings.Join(parts, "/"); {
	case address == "$export":
		return wants("GET", action{name: "export-start", run: (*Server).startExport})
	case address == "Patient/$export":
		return wants("GET", action{name: "export-start", typ: "Patient", run: (*Server).startExport})
	case address == "$import":
		return wants("POST", action{name: "import", stream: (*Server).importFile})
	case parts[0] != "_export" || len(parts) < 2 || len(parts) > 3:
		return false, nil
	case len(parts) == 3:
		return wants("GET", action{name: "export", id: parts[1], version: parts[2], stream: (*Server).exportFile})
	case method == "DELETE":
		return wants("DELETE", action{name: "export-delete", id: parts[1], run: (*Server).deleteExport})
	}
	return wants("GET", action{name: "export-status", id: parts[1], run: (*Server).exportStatus})
}

// mayExport reports whether the token allows to read every record of a type that the caller may see.
func (r *request) mayExport(typ string) bool {
	return r.principal.Can(auth.Read, typ) && r.principal.Can(auth.Search, typ)
}

func (s *Server) startExport(r *request, tx *store.Tx) (*response, error) {
	if !slices.ContainsFunc(r.Header.Values("Prefer"), func(v string) bool { return strings.Contains(v, "respond-async") }) {
		return nil, badRequest("required", "an export needs the header Prefer: respond-async")
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, badRequest("invalid", "the parameters could not be read")
	}
	q := store.BulkRequest{Address: r.base + "/" + r.PathValue("rest"), PatientsOnly: r.action.typ == "Patient"}
	if r.URL.RawQuery != "" {
		q.Address += "?" + query.Encode()
	}
	r.form = query // for the audit
	for name, values := range query {
		switch {
		case name == "_type":
			for _, typ := range strings.Split(strings.Join(values, ","), ",") {
				if !fhir.IsType(typ) {
					return nil, badRequest("invalid", "_type must list FHIR types, such as Patient,Observation")
				}
				if !r.mayExport(typ) {
					return nil, errForbidden
				}
				q.Types = append(q.Types, typ)
			}
		case len(values) != 1:
			return nil, badRequest("invalid", "give each parameter once")
		case name == "_since":
			// A "+" in an address means a space, and a careless client sends it in a time zone.
			q.Since, err = time.Parse(time.RFC3339, strings.ReplaceAll(values[0], " ", "+"))
			if err != nil {
				return nil, badRequest("invalid", "_since must be a time with a time zone, such as 2026-01-31T10:00:00Z")
			}
		case name == "_outputFormat":
			if v := strings.ReplaceAll(values[0], " ", "+"); v != ndjson && v != "application/ndjson" && v != "ndjson" {
				return nil, badRequest("not-supported", "_outputFormat can only be "+ndjson)
			}
		case name != "_format":
			return nil, badRequest("not-supported", "an export only supports _type, _since and _outputFormat")
		}
	}
	if q.Types == nil {
		for _, typ := range fhir.Types {
			if r.mayExport(typ) {
				q.Types = append(q.Types, typ)
			}
		}
	}
	if len(q.Types) == 0 {
		return nil, errForbidden
	}
	id, err := tx.StartBulkExport(r.Context(), r.principal.Caller(), q)
	if err != nil {
		return nil, err
	}
	return &response{status: http.StatusAccepted, headers: map[string]string{"Content-Location": r.base + "/_export/" + id}}, nil
}

func (s *Server) exportStatus(r *request, tx *store.Tx) (*response, error) {
	x, err := tx.BulkExport(r.Context(), r.principal.Caller(), r.action.id)
	if err != nil {
		return nil, err
	}
	output, deleted := []any{}, []any{}
	for _, f := range x.Files {
		file := fhir.Object{"type": f.Type, "url": fmt.Sprintf("%s/_export/%s/%d", r.base, x.ID, f.Number), "count": f.Records}
		if f.Deleted {
			file["type"] = "Bundle"
			deleted = append(deleted, file)
		} else {
			output = append(output, file)
		}
	}
	body, err := fhir.Marshal(fhir.Object{
		"transactionTime":     x.AsOf.UTC().Format("2006-01-02T15:04:05.000Z07:00"),
		"request":             x.Request,
		"requiresAccessToken": true,
		"output":              output,
		"deleted":             deleted,
		"error":               []any{},
	})
	return &response{status: http.StatusOK, body: body, headers: map[string]string{
		"Content-Type": "application/json", "Expires": x.Expires.UTC().Format(http.TimeFormat),
	}}, err
}

func (s *Server) deleteExport(r *request, tx *store.Tx) (*response, error) {
	return &response{status: http.StatusAccepted}, tx.DeleteBulkExport(r.Context(), r.principal.Caller(), r.action.id)
}

// exportFile sends one file of an export. The audit record is saved before the first line is sent,
// and no database connection is held while a slow caller receives.
func (s *Server) exportFile(w http.ResponseWriter, r *request) *response {
	number, err := strconv.ParseInt(r.action.version, 10, 32)
	if err != nil {
		return s.fail(r, store.ErrNotFound)
	}
	r.form = url.Values{"file": {r.action.version}} // for the audit
	inTenant := func(fn func(*store.Tx) error) error {
		return s.store.InTenant(r.Context(), r.principal.Tenant, r.principal.Caller(), fn)
	}
	var file store.BulkFile
	var records []store.Record
	err = inTenant(func(tx *store.Tx) error {
		var patients []string
		var err error
		if file, patients, err = tx.OpenBulkFile(r.Context(), r.principal.Caller(), r.action.id, int(number)); err != nil {
			return err
		}
		if !r.mayExport(file.Type) {
			return errForbidden
		}
		if records, err = tx.ReadBulkFile(r.Context(), file, 0); err != nil {
			return err
		}
		e := auditEntry(r, "success", &response{about: patients})
		e.ResourceType = file.Type
		return tx.Audit(r.Context(), e)
	})
	if err != nil {
		return s.fail(r, err)
	}

	w.Header().Set("Content-Type", ndjson)
	control := http.NewResponseController(w)
	for sent := 0; ; {
		var lines bytes.Buffer
		for _, record := range records {
			if err := exportLine(&lines, r, record); err != nil {
				s.breakOff(r, err)
			}
		}
		// A large file may take longer than a normal answer, as long as it moves.
		_ = control.SetWriteDeadline(time.Now().Add(time.Minute))
		if _, err := w.Write(lines.Bytes()); err != nil {
			s.breakOff(r, err)
		}
		if sent += len(records); sent >= file.Records {
			return nil
		}
		err := inTenant(func(tx *store.Tx) (err error) {
			records, err = tx.ReadBulkFile(r.Context(), file, sent)
			return err
		})
		if err != nil {
			s.breakOff(r, err)
		}
	}
}

// breakOff ends an answer that has begun, in a way that the caller can't take for a complete file.
func (s *Server) breakOff(r *request, err error) {
	s.log.Warn("export file not delivered", "request", r.id, "error", err)
	panic(http.ErrAbortHandler)
}

func exportLine(to *bytes.Buffer, r *request, record store.Record) error {
	line := record.Content
	if record.Deleted() {
		var err error
		line, err = fhir.Marshal(fhir.Object{"resourceType": "Bundle", "type": "transaction", "entry": []any{
			fhir.Object{"request": fhir.Object{"method": "DELETE", "url": record.Type + "/" + record.ID}},
		}})
		if err != nil {
			return err
		}
	}
	to.Write(line)
	to.WriteByte('\n')
	return nil
}

// ---- Import ----

const (
	importGroup     = 100 // lines that are saved together, because that is faster
	importGroupSize = 4 << 20
	maxImportIssues = 100 // that the answer lists
)

// importResult is the answer to an import.
type importResult struct {
	created, updated, unchanged, failed int
	issues                              []any
}

// importFile saves each line of the body as if it had been sent alone with PUT, with the same checks
// and an audit record of its own. A line that fails does not stop the others.
func (s *Server) importFile(w http.ResponseWriter, r *request) *response {
	if err := s.store.Audit(r.Context(), r.principal.Tenant, auditEntry(r, "success", nil)); err != nil {
		return s.fail(r, err)
	}
	var result importResult
	control := http.NewResponseController(w)
	lines := bufio.NewReaderSize(r.Body, 64<<10)
	for number, records, more := 0, 0, true; more; {
		// A large file may take longer than a normal request, as long as it moves.
		_ = control.SetReadDeadline(time.Now().Add(time.Minute))
		_ = control.SetWriteDeadline(time.Now().Add(3 * time.Minute))
		var group []*importLine
		for size := 0; more && len(group) < importGroup && size < importGroupSize; {
			text, err := importText(lines)
			more = err == nil
			if err != nil && err != io.EOF {
				return s.fail(r, badRequest("incomplete", fmt.Sprintf(
					"the file broke off after line %d; send it again, and what is already saved stays as it is", number)))
			}
			number++
			if text = bytes.TrimSpace(text); len(text) == 0 {
				continue
			}
			if records++; records > store.BulkFileRecords {
				return s.fail(r, &problem{http.StatusRequestEntityTooLarge, "too-costly", fmt.Sprintf(
					"a file may have at most %d records; split it and send all parts, and what is already saved stays as it is", store.BulkFileRecords), nil})
			}
			size += len(text)
			group = append(group, r.importLine(number, text))
		}
		if !s.importLines(r, group, &result) {
			return problemResponse(errBusy)
		}
	}
	body, err := result.parameters()
	if err != nil {
		return problemResponse(errInternal)
	}
	return &response{status: http.StatusOK, body: body}
}

// importText returns the next line, or io.EOF after the last one. Of a line that is too long, it
// returns just enough to show that.
func importText(from *bufio.Reader) (text []byte, err error) {
	for {
		part, err := from.ReadSlice('\n')
		text = append(text, part[:min(len(part), maxBody+1-len(text))]...)
		switch {
		case err == io.EOF && len(text) > 0:
			return text, nil // the last line needs no end; the next call finds nothing
		case err != bufio.ErrBufferFull:
			return text, err
		}
	}
}

// importLine is one record of an import.
type importLine struct {
	number  int
	request *request
	err     error // found before the transaction
}

func (r *request) importLine(number int, text []byte) *importLine {
	hr := (&http.Request{Method: "PUT", URL: &url.URL{}, Header: http.Header{"Content-Type": {"application/fhir+json"}},
		RemoteAddr: r.RemoteAddr, Body: io.NopCloser(bytes.NewReader(text))}).WithContext(r.Context())
	q := &request{Request: hr, id: r.id, base: r.base, principal: r.principal, action: action{name: "import"}}
	return &importLine{number, q, q.readImport()}
}

// readImport checks everything about a line that needs no database.
func (r *request) readImport() error {
	o, err := readObject(r)
	if err != nil {
		return err
	}
	typ, _ := o["resourceType"].(string)
	if !fhir.IsType(typ) {
		return badRequest("invalid", "resourceType must name a FHIR type")
	}
	r.action.typ = typ
	if !r.principal.Can(auth.Create, typ) || !r.principal.Can(auth.Update, typ) {
		return errForbidden
	}
	id, _ := o["id"].(string)
	if !fhir.ValidID(id) {
		return badRequest("required", "every record needs a valid id, so that sending it again does not save it twice")
	}
	r.action.id = id
	document, issues := check(r, o)
	if len(issues) > 0 {
		return &problem{http.StatusUnprocessableEntity, "invalid", "the resource is not valid", issues}
	}
	r.document = document
	return nil
}

// importRecord saves a record, unless exactly that is already saved.
func (s *Server) importRecord(r *request, tx *store.Tx) (*response, error) {
	saved, err := tx.Read(r.Context(), r.action.typ, r.action.id)
	if err == nil && saved.Same(r.document.Object) {
		r.form = url.Values{"result": {"unchanged"}}
		return &response{status: http.StatusNotModified, record: &saved, about: r.document.Patients}, nil
	} else if err != nil && !errors.Is(err, store.ErrNotFound) && !errors.Is(err, store.ErrDeleted) {
		return nil, err
	}
	r.form = nil
	return s.update(r, tx)
}

// importLines saves the lines together. If that fails, it saves them one by one, to find out which
// ones can't be saved. It returns false if the server can't go on.
func (s *Server) importLines(r *request, group []*importLine, result *importResult) bool {
	var good []*importLine
	for _, l := range group {
		if l.err == nil {
			good = append(good, l)
		}
	}
	requests := make([]*request, len(good))
	for i, l := range good {
		requests[i] = l.request
	}
	if s.askAboutCodes(r, requests...) != nil && r.Context().Err() != nil {
		return false // other errors come again when the records are saved, and are explained there
	}
	answers := map[*importLine]*response{}
	err := s.store.InTenant(r.Context(), r.principal.Tenant, r.principal.Caller(), func(tx *store.Tx) error {
		for _, l := range good {
			res, err := s.importRecord(l.request, tx)
			if err != nil {
				return err
			}
			if err := tx.Audit(r.Context(), auditEntry(l.request, "success", res)); err != nil {
				return err
			}
			answers[l] = res
		}
		return nil
	})
	if err != nil {
		clear(answers)
	}
	for _, l := range group {
		res := answers[l]
		if res == nil {
			if r.Context().Err() != nil { // the caller has gone
				return false
			}
			if l.err != nil {
				res = s.fail(l.request, l.err)
			} else {
				l.request.action.run = (*Server).importRecord
				res = s.run(l.request)
			}
		}
		switch res.status {
		case http.StatusCreated:
			result.created++
		case http.StatusOK:
			result.updated++
		case http.StatusNotModified:
			result.unchanged++
		case http.StatusServiceUnavailable:
			return false
		default:
			result.fail(l.number, res)
		}
	}
	return true
}

// fail adds a line that could not be saved to the answer.
func (x *importResult) fail(line int, res *response) {
	x.failed++
	var outcome struct{ Issue []fhir.Object }
	if json.Unmarshal(res.body, &outcome) != nil {
		return
	}
	for _, issue := range outcome.Issue {
		if len(x.issues) < maxImportIssues {
			issue["diagnostics"] = fmt.Sprintf("line %d: %v", line, issue["diagnostics"])
			x.issues = append(x.issues, issue)
		}
	}
}

func (x *importResult) parameters() ([]byte, error) {
	list := []any{}
	for _, c := range []struct {
		name string
		n    int
	}{{"created", x.created}, {"updated", x.updated}, {"unchanged", x.unchanged}, {"failed", x.failed}} {
		list = append(list, fhir.Object{"name": c.name, "valueInteger": c.n})
	}
	if len(x.issues) > 0 {
		if len(x.issues) == maxImportIssues {
			x.issues = append(x.issues, finding("warning", "incomplete", "there can be more problems; correct these and send the file again"))
		}
		list = append(list, fhir.Object{"name": "problems", "resource": fhir.Object{"resourceType": "OperationOutcome", "issue": x.issues}})
	}
	return fhir.Marshal(fhir.Object{"resourceType": "Parameters", "parameter": list})
}
