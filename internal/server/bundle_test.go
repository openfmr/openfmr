package server_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

// entry writes one entry of a Bundle. The address may be empty, and so may the resource.
func entry(fullURL, method, address, resource string, more ...string) string {
	s := `{"request":{"method":"` + method + `","url":"` + address + `"` + strings.Join(more, "") + `}`
	if fullURL != "" {
		s += `,"fullUrl":"` + fullURL + `"`
	}
	if resource != "" {
		s += `,"resource":` + resource
	}
	return s + `}`
}

func (w *world) bundle(typ string, entries ...string) reply {
	w.t.Helper()
	return w.do("POST", "/aa/fhir", `{"resourceType":"Bundle","type":"`+typ+`","entry":[`+strings.Join(entries, ",")+`]}`)
}

// statuses returns the status of every entry in an answer, such as "201 404".
func statuses(t testing.TB, r reply) string {
	t.Helper()
	var list []string
	entries, _ := r.json(t)["entry"].([]any)
	for _, e := range entries {
		list = append(list, e.(map[string]any)["response"].(map[string]any)["status"].(string))
	}
	return strings.Join(list, " ")
}

const (
	pat, enc = "urn:uuid:11111111-1111-4111-8111-111111111111", "urn:uuid:22222222-2222-4222-8222-222222222222"
	patient  = `{"resourceType":"Patient","name":[{"family":"Example"}]}`
)

func observation(subject, more string) string {
	return `{"resourceType":"Observation","status":"final","code":{"text":"x"},"subject":{"reference":"` + subject + `"}` + more + `}`
}

func TestTransactionLinksNewRecords(t *testing.T) {
	w := start(t)
	// The patient comes last, but the others can already refer to them.
	r := w.want(w.bundle("transaction",
		entry("", "GET", "Observation?status=final&_count=5", ""),
		entry("", "POST", "Observation", observation(pat, `,"encounter":{"reference":"`+enc+`"},"text":{"status":"generated","div":"<div xmlns=\"http://www.w3.org/1999/xhtml\">`+pat+`</div>"},
			"extension":[{"url":"http://example.org/of","valueReference":{"reference":"`+pat+`"}},{"url":"http://example.org/uri","valueUri":"`+pat+`"},{"url":"http://example.org/text","valueString":"`+pat+`"}]`)),
		entry(enc, "POST", "Encounter", `{"resourceType":"Encounter","status":"finished","class":{"code":"AMB"},"subject":{"reference":"`+pat+`"}}`),
		entry(pat, "POST", "Patient", patient),
	), 200)
	if got := statuses(t, r); got != "200 201 201 201" {
		t.Fatalf("statuses %s: %s", got, r.body)
	}
	b := r.json(t)
	if b["type"] != "transaction-response" {
		t.Errorf("type %v", b["type"])
	}
	list := b["entry"].([]any)
	resource := func(i int) map[string]any { return list[i].(map[string]any)["resource"].(map[string]any) }
	if n := len(resource(0)["entry"].([]any)); n != 1 {
		t.Errorf("the search inside found %d records, want the new one", n)
	}
	id := "Patient/" + resource(3)["id"].(string)
	o := resource(1)
	if got := o["subject"].(map[string]any)["reference"]; got != id {
		t.Errorf("subject %v, want %s", got, id)
	}
	if got := o["encounter"].(map[string]any)["reference"]; got != "Encounter/"+resource(2)["id"].(string) {
		t.Errorf("encounter %v", got)
	}
	x := o["extension"].([]any)
	if x[0].(map[string]any)["valueReference"].(map[string]any)["reference"] != id || x[1].(map[string]any)["valueUri"] != id {
		t.Errorf("extensions not linked: %v", x)
	}
	if x[2].(map[string]any)["valueString"] != pat || !strings.Contains(o["text"].(map[string]any)["div"].(string), pat) {
		t.Errorf("plain text was changed: %v", o)
	}
	// The links work in a later search.
	if m, _, _ := w.found("/aa/fhir/Observation?subject=" + id); len(m) != 1 {
		t.Errorf("found %v", m)
	}
	if n := w.count(`SELECT count(DISTINCT request_id) FROM audit_event WHERE action IN ('transaction', 'create') AND outcome = 'success'`); n != 1 {
		t.Errorf("%d request ids in the audit, want 1", n)
	}
	if n := w.count(`SELECT count(*) FROM audit_event`); n < 5 {
		t.Errorf("%d audit records, want one for the transaction and each entry", n)
	}
}

func TestTransactionFromAnotherServer(t *testing.T) {
	w := start(t)
	r := w.want(w.bundle("transaction",
		entry("https://old.example.org/fhir/Patient/7", "POST", "Patient", patient),
		entry("https://old.example.org/fhir/Observation/8", "POST", "Observation", observation("Patient/7", "")),
		entry("https://old.example.org/fhir/Observation/9", "POST", "Observation", observation("https://old.example.org/fhir/Patient/7", "")),
	), 200)
	list := r.json(t)["entry"].([]any)
	id := list[0].(map[string]any)["resource"].(map[string]any)["id"].(string)
	if m, _, _ := w.found("/aa/fhir/Observation?subject=Patient/" + id); len(m) != 2 {
		t.Errorf("found %v, want both", m)
	}
}

func TestTransactionIsAllOrNothing(t *testing.T) {
	w := start(t)
	w.want(w.do("PUT", "/aa/fhir/Patient/old", `{"resourceType":"Patient","id":"old"}`), 201)
	good := entry(pat, "POST", "Patient", patient)
	change := entry("", "PUT", "Patient/old", `{"resourceType":"Patient","id":"old","active":true}`)
	for name, tt := range map[string]struct {
		bad    string
		status int
		text   string
	}{
		"not valid":         {entry("", "POST", "Patient", `{"resourceType":"Patient","gender":"x"}`), 422, "Bundle.entry[2].resource.gender"},
		"wrong version":     {entry("", "DELETE", "Patient/other", "", `,"ifMatch":"W/\"9\""`), 404, "Bundle.entry[2]"},
		"missing patient":   {entry("", "POST", "Observation", observation("Patient/nobody", "")), 422, "Bundle.entry[2]"},
		"missing entry":     {entry("", "POST", "Observation", observation(enc, "")), 400, "Bundle.entry[2]"},
		"missing record":    {entry("", "GET", "Patient/nobody", ""), 404, "Bundle.entry[2]"},
		"same record twice": {change, 400, "only once"},
		"other server":      {entry("", "GET", "https://other.example.org/Patient/1", ""), 400, "Bundle.entry[2]"},
		"no resource":       {entry("", "POST", "Patient", ""), 400, "Bundle.entry[2]"},
		"conditional":       {entry("", "POST", "Patient", patient, `,"ifNoneExist":"_count=1"`), 400, "Bundle.entry[2]"},
		"bundle in bundle":  {entry("", "POST", "", `{"resourceType":"Bundle","type":"batch"}`), 400, "Bundle.entry[2]"},
		"unknown search":    {entry("", "GET", "Patient?nme=x", ""), 400, "Bundle.entry[2]"},
	} {
		t.Run(name, func(t *testing.T) {
			r := w.bundle("transaction", good, change, tt.bad)
			if r.StatusCode != tt.status || !strings.Contains(string(r.body), tt.text) {
				t.Errorf("status %d, want %d with %q: %s", r.StatusCode, tt.status, tt.text, r.body)
			}
			if r.json(t)["resourceType"] != "OperationOutcome" {
				t.Errorf("answer %s", r.body)
			}
		})
	}
	if n := w.count(`SELECT count(*) FROM resource_version`); n != 1 {
		t.Errorf("%d versions saved, want only the first", n)
	}
	if n := w.count(`SELECT count(*) FROM audit_event WHERE action IN ('create', 'update') AND outcome = 'success'`); n != 1 {
		t.Errorf("the audit has %d changes, want only the first", n)
	}
	if n := w.count(`SELECT count(*) FROM audit_event WHERE outcome <> 'success'`); n != 11 {
		t.Errorf("the audit has %d failures, want 11", n)
	}
}

func TestBatch(t *testing.T) {
	w := start(t)
	r := w.want(w.bundle("batch",
		entry("", "PUT", "Patient/a", `{"resourceType":"Patient","id":"a"}`),
		entry("", "POST", "Patient", `{"resourceType":"Patient","gender":"x"}`),
		entry("", "GET", "Patient/a", ""),
		entry("", "GET", "Patient/nobody", ""),
		entry("", "PUT", "Patient/a", `{"resourceType":"Patient","id":"a"}`, `,"ifMatch":"W/\"9\""`),
		entry("", "DELETE", "Patient/a", ""),
	), 200)
	if got := statuses(t, r); got != "201 422 200 404 412 204" {
		t.Errorf("statuses %s: %s", got, r.body)
	}
	if !strings.Contains(string(r.body), `"outcome":{`) {
		t.Errorf("no outcome: %s", r.body)
	}
}

func TestBundleRefused(t *testing.T) {
	w := start(t)
	many := make([]string, 501)
	for i := range many {
		many[i] = entry("", "GET", fmt.Sprint("Patient/", i), "")
	}
	for name, tt := range map[string]struct {
		body   string
		status int
	}{
		"other type":   {`{"resourceType":"Bundle","type":"collection"}`, 400},
		"not a bundle": {patient, 400},
		"no request":   {`{"resourceType":"Bundle","type":"batch","entry":[{"fullUrl":"` + pat + `"}]}`, 400},
		"bad entry":    {`{"resourceType":"Bundle","type":"batch","entry":[1]}`, 400},
		"bad resource": {`{"resourceType":"Bundle","type":"batch","entry":[{"resource":1}]}`, 400},
		"too many":     {`{"resourceType":"Bundle","type":"batch","entry":[` + strings.Join(many, ",") + `]}`, 413},
		"empty":        {`{"resourceType":"Bundle","type":"transaction"}`, 200},
	} {
		for _, address := range []string{"/aa/fhir", "/aa/fhir/"} {
			if r := w.do("POST", address, tt.body); r.StatusCode != tt.status {
				t.Errorf("%s: status %d, want %d: %s", name, r.StatusCode, tt.status, r.body)
			}
		}
	}
	w.token = "none"
	w.want(w.bundle("batch"), 401)
}

// Every entry needs its own permission, and reaches no more than the same request sent alone.
func TestBundlePermission(t *testing.T) {
	w := start(t)
	accessRecords(w)
	full := w.token
	w.token = w.tokenWith(map[string]any{"scope": "system/Patient.r"})
	if got := statuses(t, w.want(w.bundle("batch", entry("", "GET", "Patient/p1", ""), entry("", "GET", "Encounter/e1", ""), entry("", "DELETE", "Patient/p1", "")), 200)); got != "200 403 403" {
		t.Errorf("statuses %s", got)
	}
	w.want(w.bundle("transaction", entry("", "GET", "Patient/p1", ""), entry("", "GET", "Encounter/e1", "")), 403)
	w.token = full

	limitedCallers(t, w, func(t *testing.T, _ bool) {
		before := w.count(`SELECT count(*) FROM resource_version`)
		r := w.want(w.bundle("batch",
			entry("", "GET", "Patient/p1", ""), entry("", "GET", "Patient/p2", ""), entry("", "GET", "Observation/theirs", ""),
			entry("", "DELETE", "Observation/theirs", ""), entry("", "POST", "Patient", patient),
			entry("", "POST", "Observation", observation("Patient/p2", "")),
			entry("", "GET", "Observation?subject=Patient/p2", ""),
		), 200)
		if got := statuses(t, r); !strings.HasPrefix(got, "200 404 404 404 403 ") || strings.Contains(string(r.body), "Name2") {
			t.Errorf("statuses %s: %s", got, r.body)
		}
		for _, bad := range []string{
			entry(pat, "POST", "Patient", patient),
			entry("", "POST", "Observation", observation("Patient/p2", "")),
			entry("", "PUT", "Observation/theirs", strings.Replace(observation("Patient/p1", ""), "{", `{"id":"theirs",`, 1)),
			entry("", "GET", "Patient/p2", ""),
		} {
			if r := w.bundle("transaction", entry("", "POST", "Observation", observation("Patient/p1", "")), bad); r.StatusCode < 400 {
				t.Errorf("%s was allowed: %s", bad, r.body)
			}
		}
		if after := w.count(`SELECT count(*) FROM resource_version`); after != before {
			t.Errorf("%d records were saved", after-before)
		}
		w.want(w.bundle("transaction", entry("", "POST", "Observation", observation("Patient/p1", ""))), 200)
	})
}

// Transactions that change the same records in a different order must not block each other for ever.
func TestTransactionsAtOnce(t *testing.T) {
	w := start(t)
	a := entry("", "PUT", "Patient/a", `{"resourceType":"Patient","id":"a"}`)
	b := entry("", "PUT", "Patient/b", `{"resourceType":"Patient","id":"b"}`)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			list := []string{a, b}
			if i%2 == 0 {
				list = []string{b, a}
			}
			if r := w.bundle("transaction", list...); r.StatusCode != 200 {
				t.Errorf("status %d: %s", r.StatusCode, r.body)
			}
		})
	}
	wg.Wait()
	if n := w.count(`SELECT count(*) FROM resource_version`); n != 40 {
		t.Errorf("%d versions, want 40", n)
	}
}

// TestTemporaryAddress uses addresses that are not real UUIDs, as some programs do. They are gone before
// the references are checked, so only one that is left is a mistake.
func TestTemporaryAddress(t *testing.T) {
	w := start(t)
	visit := `{"resourceType":"Encounter","status":"finished","class":{"code":"AMB"},"subject":{"reference":"urn:uuid:patient-1"}}`
	w.want(w.bundle("transaction", entry("urn:uuid:patient-1", "POST", "Patient", `{"resourceType":"Patient"}`), entry("", "POST", "Encounter", visit)), 200)
	w.want(w.do("POST", "/aa/fhir/Encounter", visit), 422)
}
