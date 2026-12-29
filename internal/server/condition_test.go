package server_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

func numbered(id, number, more string) string {
	if id != "" {
		id = `"id":"` + id + `",`
	}
	return `{"resourceType":"Patient",` + id + `"identifier":[{"system":"http://x/mrn","value":"` + number + `"}]` + more + `}`
}

func TestConditionalRequests(t *testing.T) {
	w := start(t)
	const all, one = "/aa/fhir/Patient", "/aa/fhir/Patient?identifier=http://x/mrn%7C1"
	none := func(number string) string { return "If-None-Exist: identifier=http://x/mrn|" + number }
	first := w.want(w.do("POST", all, numbered("", "1", ""), none("1")), 201)
	id := first.json(t)["id"].(string)
	again := w.want(w.do("POST", all, numbered("", "1", `,"active":true`), none("1")), 200)
	if o := again.json(t); o["id"] != id || o["active"] != nil || again.Header.Get("ETag") != `W/"1"` || !strings.HasSuffix(again.Header.Get("Location"), "/Patient/"+id+"/_history/1") {
		t.Errorf("the existing record: %v %s", again.Header, again.body)
	}
	if r := w.want(w.do("POST", all, numbered("", "1", ""), none("1"), "Prefer: return=minimal"), 200); len(r.body) > 0 {
		t.Errorf("not minimal: %s", r.body)
	}
	w.want(w.do("POST", "/bb/fhir/Patient", numbered("", "1", ""), none("1")), 201) // another tenant

	if r := w.want(w.do("PUT", one, numbered("", "1", `,"active":true`)), 200); r.json(t)["id"] != id {
		t.Errorf("another record was changed: %s", r.body)
	}
	w.want(w.do("PUT", one, numbered(id, "1", ""), `If-Match: W/"1"`), 412)
	w.want(w.do("PUT", one, numbered(id, "1", ""), `If-Match: W/"2"`), 200)
	w.want(w.do("PUT", one, numbered("other", "1", "")), 400)
	w.want(w.do("PUT", all+"?identifier=2", numbered("", "2", "")), 201)
	if r := w.want(w.do("PUT", all+"?identifier=3", numbered("chosen", "3", "")), 201); r.json(t)["id"] != "chosen" {
		t.Errorf("the id was not kept: %s", r.body)
	}
	w.want(w.do("PUT", all+"?identifier=4", numbered("", "4", ""), `If-Match: W/"1"`), 412)

	// More than one match, or no condition at all, must never change anything.
	before := w.count(`SELECT count(*) FROM resource_version`)
	const jsonPatch = "Content-Type: application/json-patch+json"
	const activate = `[{"op":"add","path":"/active","value":true}]`
	w.want(w.do("POST", all, numbered("", "9", ""), "If-None-Exist: identifier=1,2"), 412)
	w.want(w.do("PUT", all+"?identifier=1,2", numbered("", "9", "")), 412)
	w.want(w.do("DELETE", all+"?identifier=1,2", ""), 412)
	w.want(w.do("PATCH", all+"?identifier=1,2", activate, jsonPatch), 412)
	for _, bad := range []string{"_format=json", "_count=1", "identifier=1&_sort=_id", "identifier=1&_include=Patient:organization", "idntifier=1", "%zz"} {
		w.want(w.do("PUT", all+"?"+bad, numbered("", "9", "")), 400)
		w.want(w.do("DELETE", all+"?"+bad, ""), 400)
		w.want(w.do("PATCH", all+"?"+bad, activate, jsonPatch), 400)
		if bad != "%zz" {
			w.want(w.do("POST", all, numbered("", "9", ""), "If-None-Exist: "+bad), 400)
		}
	}
	w.want(w.do("DELETE", all, ""), 405)
	w.want(w.do("PATCH", all+"?identifier=9", activate, jsonPatch), 404)
	w.want(w.do("DELETE", all+"?identifier=9", ""), 204)
	if n := w.count(`SELECT count(*) FROM resource_version`); n != before {
		t.Errorf("%d versions were saved", n-before)
	}
	w.want(w.do("PATCH", one, activate, jsonPatch), 200)
	w.want(w.do("DELETE", one, ""), 204)
	w.want(w.do("GET", all+"/"+id, ""), 410)
	w.want(w.do("POST", all, numbered("", "1", ""), none("1")), 201) // a deleted one does not count

	// It needs the permission to search, also for the linked records.
	for scope, status := range map[string]int{"system/Patient.cud": 403, "system/Patient.cruds": 201} {
		w.token = w.tokenWith(map[string]any{"scope": scope})
		w.want(w.do("POST", all, numbered("", "5", ""), none("5")), status)
		w.want(w.do("DELETE", all+"?_has:Observation:patient:code=x", ""), 403)
	}
	if n := w.count(`SELECT count(*) FROM audit_event WHERE action = 'create' AND outcome = 'success' AND query LIKE 'identifier=%'`); n < 5 {
		t.Errorf("the audit has %d conditional creates", n)
	}
}

func TestPatchRecord(t *testing.T) {
	w := start(t)
	const path, kind = "/aa/fhir/Patient/p1", "Content-Type: application/json-patch+json"
	w.want(w.do("PUT", path, numbered("p1", "1", `,"name":[{"family":"A"},{"family":"B"}]`)), 201)
	r := w.want(w.do("PATCH", path, `[{"op":"test","path":"/name/0/family","value":"A"},{"op":"replace","path":"/name/0/family","value":"Changed"},{"op":"remove","path":"/name/1"}]`, kind), 200)
	if s := string(r.body); !strings.Contains(s, `"name":[{"family":"Changed"}]`) || !strings.Contains(s, `"value":"1"`) || r.Header.Get("ETag") != `W/"2"` {
		t.Errorf("%v %s", r.Header, s)
	}
	if got, _, _ := w.found("/aa/fhir/Patient?family=changed"); len(got) != 1 {
		t.Error("a patched record can't be found by its new value")
	}
	if s := string(w.want(w.do("GET", path+"/_history", ""), 200).body); !strings.Contains(s, `"method":"PATCH"`) {
		t.Errorf("history %s", s)
	}
	for body, status := range map[string]int{
		`{`:  400,
		`{}`: 400,
		`[{"op":"test","path":"/name/0/family","value":"A"}]`:                                                                                 422,
		`[{"op":"replace","path":"/id","value":"p2"}]`:                                                                                        422,
		`[{"op":"replace","path":"/resourceType","value":"Group"}]`:                                                                           422,
		`[{"op":"add","path":"/gender","value":"SECRET"}]`:                                                                                    422,
		`[{"op":"remove","path":"/name/0"}]`:                                                                                                  422, // FHIR allows no empty lists
		`[{"op":"add","path":"/link","value":[{"type":"refer","other":{"reference":"Patient/none"}}]}]`:                                       422,
		`[{"op":"add","path":"/name/0/text","value":"` + strings.Repeat("x", 1100000) + `"},{"op":"copy","from":"/name/0","path":"/name/-"}]`: 413,
	} {
		if r := w.do("PATCH", path, body, kind); r.StatusCode != status || strings.Contains(string(r.body), "SECRET") {
			t.Errorf("%.80s: status %d, want %d: %.300s", body, r.StatusCode, status, r.body)
		}
	}
	const change = `[{"op":"add","path":"/active","value":true}]`
	w.want(w.do("PATCH", path, change, kind, `If-Match: W/"1"`), 412)
	w.want(w.do("PATCH", path, change, "Content-Type: application/fhir+json"), 415)
	w.want(w.do("PATCH", "/aa/fhir/Patient/none", change, kind), 404)
	w.want(w.bundle("batch", entry("", "PATCH", "Patient/p1", "")), 200)
	if n := w.count(`SELECT count(*) FROM resource_version`); n != 2 {
		t.Errorf("%d versions, want 2", n)
	}
	full := w.token
	w.token = w.tokenWith(map[string]any{"scope": "system/Patient.u"}) // the answer would show what it may not read
	w.want(w.do("PATCH", path, change, kind), 403)
	w.token = full

	// Nobody's change is lost when several arrive together.
	var wait sync.WaitGroup
	saved := make([]bool, 12)
	for i := range saved {
		wait.Go(func() {
			body := fmt.Sprintf(`[{"op":"add","path":"/name/-","value":{"family":"New%d"}}]`, i)
			saved[i] = w.do("PATCH", path, body, kind).StatusCode == 200
		})
	}
	wait.Wait()
	now, n := string(w.want(w.do("GET", path, ""), 200).body), 0
	for i, ok := range saved {
		if ok {
			n++
		}
		if ok != strings.Contains(now, fmt.Sprintf(`"New%d"`, i)) {
			t.Errorf("change %d: answered %t, but the record is %s", i, ok, now)
		}
	}
	if n == 0 {
		t.Error("none was saved")
	}
	w.want(w.do("DELETE", path, ""), 204)
	w.want(w.do("PATCH", path, change, kind), 410)
}

// Many devices can send the same new patient at the same moment.
func TestConditionalCreateAtOnce(t *testing.T) {
	w := start(t)
	var wait sync.WaitGroup
	for i := range 24 {
		wait.Go(func() {
			switch i % 3 {
			case 0:
				if r := w.do("POST", "/aa/fhir/Patient", numbered("", "1", ""), "If-None-Exist: identifier=1"); r.StatusCode > 201 {
					t.Errorf("status %d: %s", r.StatusCode, r.body)
				}
			case 1:
				if r := w.do("PUT", "/aa/fhir/Patient?identifier=1", numbered("", "1", "")); r.StatusCode > 201 {
					t.Errorf("status %d: %s", r.StatusCode, r.body)
				}
			default:
				r := w.bundle("transaction", entry(pat, "POST", "Patient", numbered("", "1", ""), `,"ifNoneExist":"identifier=1"`), entry("", "POST", "Observation", observation(pat, "")))
				if r.StatusCode != 200 && (r.StatusCode != 503 || r.Header.Get("Retry-After") == "") {
					t.Errorf("transaction: status %d: %s", r.StatusCode, r.body)
				}
			}
		})
	}
	wait.Wait()
	if n := w.count(`SELECT count(*) FROM resource WHERE res_type = 'Patient'`); n != 1 {
		t.Errorf("%d patients, want 1", n)
	}
}

func TestConditionalTransaction(t *testing.T) {
	w := start(t)
	w.want(w.do("PUT", "/aa/fhir/Patient/known", numbered("known", "1", "")), 201)
	w.want(w.do("PUT", "/aa/fhir/Practitioner/doc", `{"resourceType":"Practitioner","id":"doc","identifier":[{"value":"d1"}]}`), 201)
	const performer = `,"performer":[{"reference":"Practitioner?identifier=d1"}]`
	exists := func(n string) string { return `,"ifNoneExist":"identifier=` + n + `"` }

	r := w.want(w.bundle("transaction",
		entry("", "POST", "Observation", observation(pat, performer)),
		entry(pat, "POST", "Patient", numbered("", "1", ""), exists("1")),
		entry("", "POST", "Encounter", `{"resourceType":"Encounter","status":"finished","class":{"code":"A"},"subject":{"reference":"Patient?identifier=1"}}`),
	), 200)
	if got := statuses(t, r); got != "201 200 201" || strings.Count(string(r.body), `"reference":"Patient/known"`) != 2 || !strings.Contains(string(r.body), `"reference":"Practitioner/doc"`) {
		t.Errorf("%s: %s", got, r.body)
	}
	// The same visit twice adds no second patient, and what entries save does not count for conditions.
	bundle := []string{
		entry("", "DELETE", "Patient?identifier=nobody", ""),
		entry(enc, "PUT", "Patient?identifier=2", numbered("", "2", "")),
		entry("", "POST", "Observation", observation(enc, "")),
		entry("", "POST", "Patient", numbered("", "7", "")),
		entry("", "POST", "Patient", numbered("", "7", ""), exists("7")),
	}
	if got := statuses(t, w.want(w.bundle("transaction", bundle...), 200)); got != "204 201 201 201 201" {
		t.Errorf("first: %s", got)
	}
	if got := statuses(t, w.want(w.bundle("transaction", bundle[:3]...), 200)); got != "204 200 201" {
		t.Errorf("second: %s", got)
	}
	if n := w.count(`SELECT count(*) FROM resource WHERE s_patient = (SELECT rid FROM resource JOIN idx_token USING (tenant_id, rid) WHERE res_type = 'Patient' AND idx_token.code = '2')`); n != 2 {
		t.Errorf("%d observations of the patient, want 2", n)
	}

	before := w.count(`SELECT count(*) FROM resource_version`)
	for name, tt := range map[string]struct {
		entry  string
		status int
	}{
		"several matches":       {entry("", "POST", "Patient", numbered("", "7", ""), exists("7")), 412},
		"reference to nobody":   {entry("", "POST", "Observation", observation("Patient?identifier=nobody", "")), 412},
		"reference to several":  {entry("", "POST", "Observation", observation("Patient?identifier=7", "")), 412},
		"reference to anybody":  {entry("", "POST", "Observation", observation("Patient?_count=1", "")), 400},
		"the same record again": {entry("", "PUT", "Patient/known", numbered("known", "1", "")), 400},
		"the same condition":    {entry("", "POST", "Patient", numbered("", "1", ""), exists("1")), 400},
	} {
		r := w.bundle("transaction", entry("", "PUT", "Patient?identifier=1", numbered("", "1", "")), tt.entry)
		if r.StatusCode != tt.status || !strings.Contains(string(r.body), "Bundle.entry[1]") {
			t.Errorf("%s: status %d, want %d: %s", name, r.StatusCode, tt.status, r.body)
		}
	}
	if n := w.count(`SELECT count(*) FROM resource_version`); n != before {
		t.Errorf("%d versions were saved", n-before)
	}
	if got := statuses(t, w.want(w.bundle("batch", entry("", "POST", "Patient", numbered("", "1", ""), exists("1")), entry("", "DELETE", "Patient?identifier=2", "")), 200)); got != "200 204" {
		t.Errorf("batch: %s", got)
	}
}

// A search in a change must not tell a limited caller about records that they can't see.
func TestLimitedConditions(t *testing.T) {
	w := start(t)
	accessRecords(w)
	w.want(w.do("PUT", "/aa/fhir/Patient/p1", numbered("p1", "1", "")), 200)
	w.want(w.do("PUT", "/aa/fhir/Patient/p2", numbered("p2", "2", "")), 200)
	hidden := `SELECT count(*) FROM resource_version JOIN resource USING (tenant_id, rid) WHERE id = ANY('{p2,theirs,both,left}')`
	before := w.count(hidden)
	const kind = "Content-Type: application/json-patch+json"
	const change = `[{"op":"add","path":"/language","value":"ne"}]`
	limitedCallers(t, w, func(t *testing.T, _ bool) {
		same := func(method, hidden, missing, body string, headers ...string) {
			t.Helper()
			a, b := w.do(method, "/aa/fhir/"+hidden, body, headers...), w.do(method, "/aa/fhir/"+missing, body, headers...)
			if answer(a) != answer(b) {
				t.Errorf("%s %s: %s\nbut for a record that does not exist: %s", method, hidden, answer(a), answer(b))
			}
		}
		same("PATCH", "Patient/p2", "Patient/none", change, kind)
		same("PATCH", "Observation/theirs", "Observation/none", change, kind)
		same("PATCH", "Patient?identifier=2", "Patient?identifier=none", change, kind)
		same("DELETE", "Observation?_id=theirs", "Observation?_id=none", "")
		same("DELETE", "Observation?patient.identifier=2", "Observation?patient.identifier=none", "")
		same("PUT", "Patient?identifier=2", "Patient?identifier=none", numbered("", "2", ""))
		same("PUT", "Patient?identifier=2", "Patient?identifier=none", numbered("p2", "2", ""))
		a := w.do("POST", "/aa/fhir/Patient", numbered("", "2", ""), "If-None-Exist: identifier=2")
		b := w.do("POST", "/aa/fhir/Patient", numbered("", "2", ""), "If-None-Exist: identifier=none")
		if a.StatusCode != 403 || answer(a) != answer(b) {
			t.Errorf("create: %s\nbut without a match: %s", answer(a), answer(b))
		}
		link := func(n string) reply {
			return w.bundle("transaction", entry("", "POST", "Observation", observation("Patient?identifier="+n, "")))
		}
		if a, b := link("2"), link("none"); a.StatusCode != 412 || answer(a) != answer(b) {
			t.Errorf("reference: %s\nbut without a match: %s", answer(a), answer(b))
		}
		w.want(link("1"), 200)
		w.want(w.do("POST", "/aa/fhir/Patient", numbered("", "1", ""), "If-None-Exist: identifier=1"), 200)
		w.want(w.do("PATCH", "/aa/fhir/Patient/p1", change, kind), 200)
		// A patch can't move a record to somebody else.
		w.want(w.do("PATCH", "/aa/fhir/Observation/mine", `[{"op":"replace","path":"/subject/reference","value":"Patient/p2"}]`, kind), 422)
	})
	if after := w.count(hidden); after != before {
		t.Errorf("%d hidden records were changed", after-before)
	}
}
