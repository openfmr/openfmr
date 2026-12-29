package server_test

import (
	"fmt"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/store"
)

// allow lists the patients of tenant aa that a user may reach.
func (w *world) allow(user string, patients ...string) {
	w.t.Helper()
	key := store.AccessKey{Tenant: "aa", Issuer: w.url + "/dev", Subject: user}
	if err := store.SetAccess(w.t.Context(), w.admin, key, store.AccessRule{Patients: patients}); err != nil {
		w.t.Fatal(err)
	}
}

// answer is everything that a caller can compare, except the request id and the time.
func answer(r reply) string {
	h := r.Header.Clone()
	h.Del("X-Request-Id")
	h.Del("Date")
	return fmt.Sprint(r.StatusCode, h, string(r.body))
}

// found returns the matches and the included records of a search, over all pages.
func (w *world) found(path string) (matches, included []string, total string) {
	w.t.Helper()
	matches, included = []string{}, []string{}
	for path != "" {
		b := w.want(w.do("GET", path, ""), 200).json(w.t)
		path, total = "", fmt.Sprint(b["total"])
		for _, l := range b["link"].([]any) {
			if l := l.(map[string]any); l["relation"] == "next" {
				path = strings.TrimPrefix(l["url"].(string), w.url)
			}
		}
		entries, _ := b["entry"].([]any)
		for _, e := range entries {
			e := e.(map[string]any)
			x := e["resource"].(map[string]any)
			name := fmt.Sprint(x["resourceType"], "/", x["id"])
			if e["search"].(map[string]any)["mode"] == "match" {
				matches = append(matches, name)
			} else if !slices.Contains(included, name) { // another page may include it too
				included = append(included, name)
			}
		}
	}
	slices.Sort(matches)
	slices.Sort(included)
	return matches, included, total
}

// limitedCallers runs a test for every way in which a caller can be limited to patients p1 and,
// except for the first, p3.
func limitedCallers(t *testing.T, w *world, test func(t *testing.T, many bool)) {
	full, normal := w.token, store.MaxLinked
	w.allow("nurse", "p1", "p3")
	// p1 is in a team because of a record, and p3 because somebody listed them. "doc" is only the
	// record that says so here, because the tests change the records of p1.
	w.team("ward", store.TeamRule{}, "member")
	w.changeTeam("ward", store.TeamChange{AddPatients: []string{"p3"}})
	w.exec(`INSERT INTO access_team_source SELECT tenant_id, team_id, 'visit', 'Location/x' FROM access_team`)
	w.exec(`INSERT INTO access_link (tenant_id, rid, patient_rid, kind, target) SELECT 1, d.rid, p.rid, 'visit', 'Location/x' FROM resource d, resource p WHERE d.id = 'doc' AND p.id = 'p1'`)
	w.exec(`UPDATE tenant_issuer SET team_claim = 'groups' WHERE tenant_id = 1`)
	// Here p1 is on the user's list, and p3 is an emergency.
	w.allow("helper", "p1")
	w.team("help", store.TeamRule{EmergencyHours: 1}, "helper")
	w.exec(`INSERT INTO access_emergency (tenant_id, patient_rid, issuer, subject, reason, ends_at)
		SELECT 1, rid, $1, 'helper', 'x', now() + interval '1 hour' FROM resource WHERE tenant_id = 1 AND id = 'p3'`, w.url+"/dev")
	for _, tt := range []struct {
		name   string
		claims map[string]any
		most   int
	}{
		{"patient scope", map[string]any{"scope": "patient/*.cruds launch/patient", "patient": "p1"}, normal},
		{"patient scope and others", map[string]any{"scope": "system/*.cruds patient/Observation.r user/*.cruds", "patient": "p1"}, normal},
		{"list", map[string]any{"scope": "user/*.cruds", "sub": "nurse"}, normal},
		{"list for an app", map[string]any{"scope": "system/*.cruds", "sub": "nurse"}, normal},
		{"long list", map[string]any{"scope": "user/*.cruds", "sub": "nurse"}, 0},
		{"team", map[string]any{"scope": "user/*.cruds", "sub": "member"}, normal},
		{"long list of a team", map[string]any{"scope": "user/*.cruds", "sub": "member"}, 0},
		{"emergency", map[string]any{"scope": "user/*.cruds", "sub": "helper"}, normal},
		{"emergency and a long list", map[string]any{"scope": "user/*.cruds", "sub": "helper"}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			defer func(was testing.TB) { w.t, w.token, store.MaxLinked = was, full, normal }(w.t)
			w.t, w.token, store.MaxLinked = t, w.tokenWith(tt.claims), tt.most
			test(t, tt.claims["patient"] == nil)
		})
	}
}

// accessRecords saves records of three patients. A limited caller must not see p2.
func accessRecords(w *world) {
	put := func(typ, id, fields string) {
		w.t.Helper()
		if r := w.do("PUT", "/aa/fhir/"+typ+"/"+id, `{"resourceType":"`+typ+`","id":"`+id+`"`+fields+`}`); r.StatusCode > 201 {
			w.t.Fatalf("%s/%s: %d %s", typ, id, r.StatusCode, r.body)
		}
	}
	obs := func(id, fields string) {
		w.t.Helper()
		put("Observation", id, `,"status":"final","valueQuantity":{"value":7},"component":[{"code":{"coding":[{"code":"k1"}]},"valueQuantity":{"value":5}},
			{"code":{"coding":[{"code":"k2"}]},"valueQuantity":{"value":50}}],`+fields)
	}
	put("Practitioner", "doc", `,"name":[{"family":"Doc"}]`)
	for n, id := range []string{"p1", "p2", "p3"} {
		put("Patient", id, fmt.Sprintf(`,"name":[{"family":"Name%d"}],"generalPractitioner":[{"reference":"Practitioner/doc"}]`, n+1))
	}
	put("Encounter", "e1", `,"status":"finished","class":{"code":"A"},"subject":{"reference":"Patient/p1"}`)
	put("Encounter", "e2", `,"status":"finished","class":{"code":"A"},"subject":{"reference":"Patient/p2"}`)
	const p1, p2, doc = `"subject":{"reference":"Patient/p1"}`, `"subject":{"reference":"Patient/p2"}`, `,"performer":[{"reference":"Practitioner/doc"}]`
	const c1, c2 = `"code":{"coding":[{"code":"c1"},{"code":"x1"}]},`, `"code":{"coding":[{"code":"c2"},{"code":"x2"}]},`
	obs("mine", c1+p1+doc+`,"encounter":{"reference":"Encounter/e2"},"focus":[{"reference":"Patient/p2"},{"reference":"Patient/p1"}]`)
	obs("theirs", c2+p2+doc+`,"encounter":{"reference":"Encounter/e1"},"focus":[{"reference":"Patient/p1"}]`)
	obs("both", c2+p1+`,"performer":[{"reference":"Patient/p2"}]`)
	obs("both3", c1+`"subject":{"reference":"Patient/p3"},"performer":[{"reference":"Patient/p2"}]`)
	obs("nobody", c2+`"subject":{"reference":"Group/p1"}`)
	obs("arrived", c2+p2)
	obs("arrived", c1+p1)
	obs("left", c1+p1)
	obs("left", c2+p2)
	for id, whose := range map[string]string{"deleted-mine": p1, "deleted-theirs": p2} {
		obs(id, c1+whose)
		w.want(w.do("DELETE", "/aa/fhir/Observation/"+id, ""), 204)
	}
	put("Task", "task", `,"status":"ready","intent":"order","for":{"reference":"Patient/p1"}`)
}

func TestLimitedReading(t *testing.T) {
	w := start(t)
	accessRecords(w)
	limitedCallers(t, w, func(t *testing.T, _ bool) {
		get := func(path string) reply { t.Helper(); return w.do("GET", "/aa/fhir/"+path, "") }
		for path, status := range map[string]int{
			"Patient/p1": 200, "Encounter/e1": 200, "Observation/mine": 200, "Observation/arrived": 200, "Practitioner/doc": 200,
			"Practitioner/doc/_history": 200, "Observation/mine/_history/1": 200, "Observation/arrived/_history/2": 200,
			"Observation/deleted-mine": 410, "Observation/deleted-mine/_history": 200, "Observation/deleted-mine/_history/1": 200,
		} {
			if r := get(path); r.StatusCode != status {
				t.Errorf("%s: status %d, want %d; %s", path, r.StatusCode, status, r.body)
			}
		}
		// What the caller may not see must look exactly like what does not exist.
		for _, name := range []string{"Patient/p2", "Encounter/e2", "Observation/theirs", "Observation/both", "Observation/both3", "Observation/nobody",
			"Observation/left", "Observation/deleted-theirs", "Task/task"} {
			typ, _, _ := strings.Cut(name, "/")
			for _, rest := range []string{"", "/_history", "/_history/1", "/_history/2", "/_history?_count=1"} {
				r, none := get(name+rest), get(typ+"/none"+rest)
				if r.StatusCode != 404 || answer(r) != answer(none) {
					t.Errorf("%s%s: %s\nbut for a record that does not exist: %s", name, rest, answer(r), answer(none))
				}
			}
		}
		// The first version belonged to somebody else.
		if r, none := get("Observation/arrived/_history/1"), get("Observation/none/_history/1"); answer(r) != answer(none) {
			t.Errorf("an old version of another patient: %s", answer(r))
		}
		h := w.want(get("Observation/arrived/_history?_count=1"), 200)
		b := h.json(t)
		if fmt.Sprint(b["total"]) != "1" || len(b["entry"].([]any)) != 1 || strings.Contains(string(h.body), "p2") || strings.Contains(string(h.body), "next") {
			t.Errorf("history = %s", h.body)
		}
		if n := fmt.Sprint(w.want(get("Observation/deleted-mine/_history"), 200).json(t)["total"]); n != "2" {
			t.Errorf("versions of a deleted record = %s, want 2", n)
		}
	})

	// The audit record does tell them apart.
	if n := w.count(`SELECT count(*) FROM audit_event WHERE outcome = 'denied' AND res_id = 'theirs' AND action = 'read'`); n != 9 {
		t.Errorf("denied reads in the audit = %d, want 9", n)
	}
	if n := w.count(`SELECT count(*) FROM audit_event WHERE outcome = 'denied' AND res_id = 'none'`); n != 0 {
		t.Errorf("%d reads of nothing are called denied", n)
	}
	if n := w.count(`SELECT count(*) FROM audit_event JOIN audit_patient USING (tenant_id, audit_id) WHERE outcome = 'denied' AND patient_id = 'p2' AND action = 'read'`); n != 9 {
		t.Errorf("denied reads of p2 in the audit = %d, want 9", n)
	}
}

func TestLimitedSearch(t *testing.T) {
	w := start(t)
	accessRecords(w)
	normal := store.MaxLinked
	limitedCallers(t, w, func(t *testing.T, list bool) {
		patients := "Patient/p1"
		if list {
			patients = "Patient/p1 Patient/p3"
		}
		for _, tt := range []struct{ query, matches, included string }{
			{"Observation?", "Observation/arrived Observation/mine", ""},
			{"Observation?code=c1", "Observation/arrived Observation/mine", ""},
			{"Observation?code=c2", "", ""},
			{"Observation?code=x1", "Observation/arrived Observation/mine", ""}, // second codings
			{"Observation?code=x2", "", ""},
			{"Observation?code=x1,x2,c2", "Observation/arrived Observation/mine", ""},
			{"Observation?code:not=c1", "", ""},
			{"Observation?patient=p2", "", ""},
			{"Observation?patient=p1,p2", "Observation/arrived Observation/mine", ""},
			{"Observation?subject=p2", "", ""},
			{"Observation?subject=Group/p1", "", ""},
			{"Observation?performer=Patient/p2", "", ""},
			{"Observation?patient:missing=true", "", ""},
			{"Observation?_id=mine,theirs,left,deleted-mine", "Observation/mine", ""},
			{"Observation?component-code-value-quantity=k2$gt40", "Observation/arrived Observation/mine", ""}, // every record has this
			{"Observation?component-code-value-quantity=k1$gt40", "", ""},
			{"Observation?combo-code-value-quantity=k2$gt40", "Observation/arrived Observation/mine", ""},
			{"Observation?code-value-quantity=c1$gt5", "Observation/arrived Observation/mine", ""},
			{"Observation?code-value-quantity=c2$gt5", "", ""},
			{"Observation?code-value-quantity=c2$gt5,x2$gt5", "", ""},
			{"Observation?code-value-quantity=c2$gt5,x1$gt5", "Observation/arrived Observation/mine", ""},
			{"Patient?", patients, ""},
			{"Patient?family=name2", "", ""},
			{"Practitioner?", "Practitioner/doc", ""},
			{"Task?", "", ""},
			{"Task?status=ready", "", ""},

			{"Observation?_id=mine&_include=Observation:focus:Patient", "Observation/mine", "Patient/p1"},
			{"Observation?_id=mine&_include=Observation:encounter", "Observation/mine", ""},
			{"Observation?_id=mine&_include=Observation:patient&_include=Observation:performer:Practitioner", "Observation/mine", "Patient/p1 Practitioner/doc"},
			{"Patient?_id=p1&_revinclude=Observation:patient", "Patient/p1", "Observation/arrived Observation/mine"},
			{"Patient?_id=p1&_revinclude=Observation:focus", "Patient/p1", "Observation/mine"},
			{"Patient?_id=p1&_revinclude=Task:patient", "Patient/p1", ""},
			{"Practitioner?_revinclude=Observation:performer", "Practitioner/doc", "Observation/mine"},
			{"Practitioner?_revinclude=Patient:general-practitioner", "Practitioner/doc", patients},

			{"Observation?focus:Patient.family=name2", "", ""},
			{"Observation?focus:Patient.family=name1", "Observation/mine", ""},
			{"Observation?encounter.status=finished", "", ""},
			{"Observation?encounter.patient.family=name2", "", ""},
			{"Encounter?_has:Observation:encounter:status=final", "", ""},
			{"Patient?_has:Observation:focus:code=c2", "", ""},
			{"Patient?_has:Observation:focus:code=c1", "Patient/p1", ""},
			{"Patient?_has:Observation:patient:code=c2", "", ""},
			{"Patient?_has:Observation:patient:code=x2", "", ""},
			// p3 has such records too, but they also belong to p2.
			{"Patient?_has:Observation:patient:code=c1", "Patient/p1", ""},
			{"Patient?_has:Observation:patient:code=x1", "Patient/p1", ""},
			{"Patient?_has:Observation:patient:status=final", "Patient/p1", ""},
			{"Patient?_has:Observation:patient:component-code-value-quantity=k2$gt40", "Patient/p1", ""},
			{"Patient?_has:Observation:patient:code-value-quantity=c1$gt5", "Patient/p1", ""},
			{"Patient?_has:Observation:patient:code-value-quantity=c2$gt5", "", ""},
			{"Patient?_has:Observation:patient:code:not=c1", "", ""},
			{"Patient?_has:Task:patient:status=ready", "", ""},
			{"Practitioner?_has:Patient:general-practitioner:family=name2", "", ""},
			{"Practitioner?_has:Patient:general-practitioner:family=name1", "Practitioner/doc", ""},
			{"Practitioner?_has:Observation:performer:code=c2", "", ""},
			{"Practitioner?_has:Observation:performer:code=c1", "Practitioner/doc", ""},
			{"Practitioner?_has:Observation:performer:code-value-quantity=c2$gt5,x2$gt5", "", ""},
			{"Practitioner?_has:Observation:performer:component-code-value-quantity=k2$gt40", "Practitioner/doc", ""},
			{"Practitioner?_has:Observation:performer:patient.family=name2", "", ""},
			{"Practitioner?_has:Observation:performer:encounter.status=finished", "", ""},
			{"Practitioner?_has:Observation:performer:focus:Patient.family=name2", "", ""},
			{"Practitioner?_has:Patient:general-practitioner:_has:Observation:patient:code=x2", "", ""},
			{"Practitioner?_has:Patient:general-practitioner:_has:Observation:patient:code=x1", "Practitioner/doc", ""},
		} {
			for _, store.MaxLinked = range []int{normal, 0} {
				for _, count := range []string{"1", "50"} {
					matches, included, total := w.found("/aa/fhir/" + tt.query + "&_total=accurate&_count=" + count)
					if strings.Join(matches, " ") != tt.matches || strings.Join(included, " ") != tt.included || total != fmt.Sprint(len(matches)) {
						t.Errorf("%s (limit %d, _count=%s): found %v, included %v, total %s", tt.query, store.MaxLinked, count, matches, included, total)
					}
				}
			}
		}
		// Following a page after a record that the caller can't see.
		full := w.token
		w.token = w.tokenWith(nil)
		next := w.want(w.do("GET", "/aa/fhir/Observation?_id=theirs,nobody&_count=1", ""), 200).json(t)["link"].([]any)[1].(map[string]any)["url"].(string)
		w.token = full
		if r := w.do("GET", strings.TrimPrefix(next, w.url), ""); r.StatusCode != 400 {
			t.Errorf("a cursor shows that a hidden record exists: %d %s", r.StatusCode, r.body)
		}
	})
}

func TestLimitedWriting(t *testing.T) {
	w := start(t)
	accessRecords(w)
	hidden := `SELECT count(*) FROM resource_version JOIN resource USING (tenant_id, rid)
		WHERE id = ANY('{p2,e2,theirs,both,both3,nobody,left,deleted-theirs,task,doc,none}')`
	before := w.count(hidden)
	limitedCallers(t, w, func(t *testing.T, list bool) {
		obs := func(id, fields string) string {
			if id != "" {
				id = `"id":"` + id + `",`
			}
			return `{"resourceType":"Observation",` + id + `"status":"final","code":{"text":"x"}` + fields + `}`
		}
		const mine, theirs = `,"subject":{"reference":"Patient/p1"}`, `,"subject":{"reference":"Patient/p2"}`
		for _, id := range []string{"theirs", "both", "nobody", "left", "deleted-theirs"} {
			for _, headers := range [][]string{nil, {`If-Match: W/"1"`}} {
				for _, body := range []string{mine, theirs, ""} {
					r, none := w.do("PUT", "/aa/fhir/Observation/"+id, obs(id, body), headers...), w.do("PUT", "/aa/fhir/Observation/none", obs("none", body), headers...)
					if r.StatusCode != 404 || answer(r) != answer(none) {
						t.Errorf("update %s: %s\nbut for a record that does not exist: %s", id, answer(r), answer(none))
					}
				}
				r, none := w.do("DELETE", "/aa/fhir/Observation/"+id, "", headers...), w.do("DELETE", "/aa/fhir/Observation/none", "", headers...)
				if r.StatusCode != 404 || answer(r) != answer(none) {
					t.Errorf("delete %s: %s\nbut for a record that does not exist: %s", id, answer(r), answer(none))
				}
			}
		}
		for _, id := range []string{"p2", "none"} {
			w.want(w.do("PUT", "/aa/fhir/Patient/"+id, `{"resourceType":"Patient","id":"`+id+`"}`), 404)
			w.want(w.do("DELETE", "/aa/fhir/Patient/"+id, ""), 404)
		}

		post := func(typ, body string) reply { t.Helper(); return w.do("POST", "/aa/fhir/"+typ, body) }
		id := w.want(post("Observation", obs("", mine)), 201).json(t)["id"].(string)
		path := "/aa/fhir/Observation/" + id
		w.want(w.do("GET", path, ""), 200)
		nobody := answer(w.want(post("Observation", obs("", `,"subject":{"reference":"Patient/none"}`)), 422))
		for _, fields := range []string{theirs, mine + `,"performer":[{"reference":"Patient/p2"}]`, mine + `,"focus":[{"reference":"Patient/p2"}]`} {
			if r := post("Observation", obs("", fields)); answer(r) != nobody {
				t.Errorf("create with%s: %s, want the same as for a patient that does not exist", fields, answer(r))
			}
			if r := w.do("PUT", path, obs(id, fields)); answer(r) != nobody {
				t.Errorf("update to%s: %s, want the same as for a patient that does not exist", fields, answer(r))
			}
		}
		// These would belong to nobody, or change what everybody shares.
		w.want(post("Observation", obs("", "")), 403)
		w.want(w.do("PUT", path, obs(id, "")), 403)
		w.want(post("Patient", `{"resourceType":"Patient"}`), 403)
		w.want(post("Practitioner", `{"resourceType":"Practitioner"}`), 403)
		w.want(post("Task", `{"resourceType":"Task","status":"ready","intent":"order","for":{"reference":"Patient/p1"}}`), 403)
		for _, id := range []string{"doc", "none"} {
			w.want(w.do("PUT", "/aa/fhir/Practitioner/"+id, `{"resourceType":"Practitioner","id":"`+id+`"}`), 403)
			w.want(w.do("DELETE", "/aa/fhir/Practitioner/"+id, ""), 403)
		}
		if r := w.want(w.do("GET", path, ""), 200); r.Header.Get("ETag") != `W/"1"` {
			t.Errorf("a refused update was saved: %s", r.body)
		}

		// Everything else works as usual.
		if list {
			w.want(w.do("PUT", path, obs(id, `,"subject":{"reference":"Patient/p3"}`)), 200)
			if n := fmt.Sprint(w.want(w.do("GET", path+"/_history", ""), 200).json(t)["total"]); n != "2" {
				t.Errorf("versions = %s, want 2, because both patients are in reach", n)
			}
		}
		w.want(w.do("PUT", "/aa/fhir/Patient/p1", `{"resourceType":"Patient","id":"p1","active":true}`), 200)
		w.want(w.do("DELETE", path, "", `If-Match: W/"9"`), 412)
		w.want(w.do("DELETE", path, ""), 204)
		w.want(w.do("DELETE", path, ""), 204)
		w.want(w.do("GET", path, ""), 410)
		w.want(w.do("PUT", path, obs(id, mine)), 201)
	})
	if after := w.count(hidden); after != before {
		t.Errorf("hidden records have %d versions, want %d", after, before)
	}
}

// A record can move to another patient while a request waits for it.
func TestLimitedWritingAtTheSameTime(t *testing.T) {
	w := start(t)
	accessRecords(w)
	w.token = w.tokenWith(map[string]any{"scope": "patient/*.cruds", "patient": "p1"})
	body := `{"resourceType":"Observation","id":"mine","status":"final","code":{"text":"x"},"subject":{"reference":"Patient/p1"}}`
	tx, err := w.admin.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	run := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	run(`SELECT FROM resource WHERE id IN ('mine', 'theirs') FOR UPDATE`)

	// Waiting for the lock on a hidden record would show that it exists.
	done := make(chan reply, 1)
	go func() { done <- w.do("DELETE", "/aa/fhir/Observation/theirs", "") }()
	select {
	case r := <-done:
		w.want(r, 404)
	case <-time.After(8 * time.Second): // before the server gives up on the lock
		t.Error("the answer for a hidden record waits for other changes to it")
		<-done
	}

	go func() { done <- w.do("PUT", "/aa/fhir/Observation/mine", body) }()
	for waiting := false; !waiting; time.Sleep(10 * time.Millisecond) {
		if err := tx.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_locks WHERE NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	run(`UPDATE resource SET version_id = 2 WHERE id = 'mine'`)
	run(`INSERT INTO resource_version (tenant_id, rid, version_id, res_type, last_updated, method, content, dict_id, patients)
		SELECT v.tenant_id, v.rid, 2, v.res_type, v.last_updated, 'PUT', v.content, v.dict_id, ARRAY(SELECT rid FROM resource WHERE id = 'p2')
		FROM resource_version v JOIN resource r USING (tenant_id, rid) WHERE r.id = 'mine' AND v.version_id = 1`)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.want(<-done, 404)
}

func TestWhoIsLimited(t *testing.T) {
	w := start(t)
	accessRecords(w)
	setting := func(users, claim string) {
		t.Helper()
		if err := database.SetIssuerAccess(t.Context(), w.admin, "aa", w.url+"/dev", users, claim); err != nil {
			t.Fatal(err)
		}
	}
	key := store.AccessKey{Tenant: "aa", Issuer: w.url + "/dev", Subject: "boss"}
	if err := store.SetAccess(t.Context(), w.admin, key, store.AccessRule{AllPatients: true}); err != nil {
		t.Fatal(err)
	}
	w.allow("nurse", "p1")
	w.allow("nobody")
	const all, one, none, refused = "p1 p2 p3", "p1", "", "403"
	for _, tt := range []struct {
		users, sub, scope string
		patient           any
		want              string
	}{
		{"listed", "new", "user/*.rs", nil, refused},
		{"listed", "nurse", "user/*.rs", nil, one},
		{"listed", "nobody", "user/*.rs", nil, none},
		{"listed", "boss", "user/*.rs", nil, all},
		{"listed", "app", "system/*.rs", nil, all},
		{"listed", "app", "system/*.rs user/*.rs", nil, refused},
		{"listed", "nurse", "system/*.rs", nil, one},
		{"all", "new", "user/*.rs", nil, all},
		{"all", "nurse", "user/*.rs", nil, one},
		{"all", "nobody", "user/*.rs", nil, none},

		{"listed", "new", "patient/*.rs", "p1", one},
		{"listed", "new", "patient/*.rs user/*.rs", "p1", refused},
		{"all", "new", "patient/*.rs user/*.rs system/*.rs", "p1", one},
		{"listed", "boss", "patient/*.rs", "p1", one},
		{"listed", "nurse", "patient/*.rs", "p1", one},
		{"listed", "nurse", "patient/*.rs", "p2", refused}, // the list still counts
		{"listed", "nobody", "patient/*.rs", "p1", refused},
		{"all", "new", "patient/*.rs", "nothere", refused},
		{"all", "new", "patient/*.rs", "doc", refused}, // not a patient
		{"all", "new", "patient/*.rs", nil, refused},
		{"all", "new", "patient/*.rs user/*.rs", nil, refused},
		{"all", "new", "patient/*.rs", "", refused},
		{"all", "new", "patient/*.rs", []string{"p1"}, refused},
		{"all", "new", "patient/*.rs", "Patient/p1", refused},
		{"all", "new", "user/*.rs", "p1", all}, // only patient/ scopes use the claim
	} {
		setting(tt.users, "")
		w.token = w.tokenWith(map[string]any{"scope": tt.scope, "sub": tt.sub, "patient": tt.patient})
		r := w.do("GET", "/aa/fhir/Patient?_sort=_lastUpdated", "")
		got := fmt.Sprint(r.StatusCode)
		if r.StatusCode == 200 {
			ids, _ := w.searchAll("/aa/fhir/Patient")
			slices.Sort(ids)
			got = strings.Join(ids, " ")
		}
		if got != tt.want {
			t.Errorf("users %s, %s with %q and patient %v: got %q, want %q", tt.users, tt.sub, tt.scope, tt.patient, got, tt.want)
		}
	}
	if n := w.count(`SELECT count(*) FROM audit_event WHERE subject = 'new' AND outcome = 'denied'`); n == 0 {
		t.Error("refused requests are not in the audit as denied")
	}

	// Another tenant that trusts the same login server has its own rules.
	w.token = w.tokenWith(map[string]any{"scope": "user/*.rs", "sub": "nurse"})
	w.want(w.do("GET", "/bb/fhir/Patient", ""), 200)

	setting("listed", "https://example.org/patient")
	w.token = w.tokenWith(map[string]any{"scope": "patient/*.rs", "https://example.org/patient": "p1", "patient": "p2"})
	w.want(w.do("GET", "/aa/fhir/Patient/p1", ""), 200)
	w.want(w.do("GET", "/aa/fhir/Patient/p2", ""), 404)
	w.token = w.tokenWith(map[string]any{"scope": "patient/Observation.rs", "https://example.org/patient": "p1"})
	w.want(w.do("GET", "/aa/fhir/Patient/p1", ""), 403) // the scope still decides the types
}

// patientsOf returns the patients that a test record belongs to.
func (r *record) patientsOf() (ids []string) {
	if r.typ == "Patient" {
		return []string{r.id}
	}
	for _, l := range slices.Concat(r.links["subject"], r.links["performer"]) {
		if id, ok := strings.CutPrefix(l, "Patient/"); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

// TestLimitedSearchMatchesSimpleCheck compares random searches by limited callers with a simple check
// in Go. Hidden records must have no effect at all, so the check runs as if they did not exist.
func TestLimitedSearchMatchesSimpleCheck(t *testing.T) {
	w := start(t)
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 0))
	all := w.linkedRecords(r, "aa", 160)
	for _, x := range all {
		if x.typ != "Patient" && r.IntN(12) == 0 {
			w.want(w.do("DELETE", "/aa/fhir/"+x.typ+"/"+x.id, ""), 204)
			x.deleted = true
		}
	}
	lists := map[string][]string{"two": {"p1", "p2"}, "eight": {"p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8"}}
	for user, patients := range lists {
		w.allow(user, patients...)
	}
	normal := store.MaxLinked
	defer func() { store.MaxLinked = normal }()
	// With 5, one list is short and the other long. With 0, nothing is looked up first.
	for _, store.MaxLinked = range []int{normal, 5, 0} {
		notEmpty := 0
		const times = 150
		for range times {
			user := pick(r, "two", "eight", "eight", "eight", "")
			reach := lists[user]
			if user == "" {
				reach = []string{"p3"}
				w.token = w.tokenWith(map[string]any{"scope": "patient/*.s", "patient": "p3"})
			} else {
				w.token = w.tokenWith(map[string]any{"scope": "user/*.s", "sub": user})
			}
			var visible []*record
			for _, x := range all {
				of := x.patientsOf()
				if !x.deleted && (x.typ == "Practitioner" || len(of) > 0 && !slices.ContainsFunc(of, func(id string) bool { return !slices.Contains(reach, id) })) {
					visible = append(visible, x)
				}
			}

			typ := pick(r, "Practitioner", "Patient", "Encounter", "Observation")
			var rules []*rule
			for range r.IntN(3) {
				rules = append(rules, randomRule(r, typ, r.IntN(4)))
			}
			form := url.Values{"_count": {pick(r, "3", "50")}, "_total": {"accurate"}}
			if r.IntN(2) == 0 {
				form.Set("_sort", "_lastUpdated")
			}
			for _, c := range rules {
				form.Add(c.query())
			}
			from := pick(r, map[string][]string{
				"Practitioner": {"Observation:performer", "Encounter:practitioner", "Patient:general-practitioner"},
				"Patient":      {"Observation:performer", "Observation:subject", "Encounter:subject", "Patient:general-practitioner"},
				"Encounter":    {"Observation:encounter", "Encounter:subject", "Encounter:practitioner"},
				"Observation":  {"Observation:subject", "Observation:performer", "Observation:encounter"},
			}[typ]...)
			source, link, _ := strings.Cut(from, ":")
			back := source != typ
			if back {
				form.Set("_revinclude", from)
			} else {
				form.Set("_include", from)
			}

			var matched []*record
			want, wantIncluded := []string{}, []string{}
			for _, x := range visible {
				if x.typ == typ && !slices.ContainsFunc(rules, func(c *rule) bool { return !c.matches(x, visible) }) {
					matched = append(matched, x)
					want = append(want, x.typ+"/"+x.id)
				}
			}
			for _, x := range visible {
				if slices.ContainsFunc(matched, func(m *record) bool {
					if back {
						return x.typ == source && slices.Contains(x.links[link], m.typ+"/"+m.id)
					}
					return slices.Contains(m.links[link], x.typ+"/"+x.id)
				}) {
					wantIncluded = append(wantIncluded, x.typ+"/"+x.id)
				}
			}
			slices.Sort(want)
			slices.Sort(wantIncluded)
			got, included, total := w.found("/aa/fhir/" + typ + "?" + form.Encode())
			if !slices.Equal(got, want) || !slices.Equal(included, wantIncluded) || total != fmt.Sprint(len(want)) {
				query, _ := url.QueryUnescape(form.Encode())
				t.Fatalf("limit %d, patients %v: %s?%s (total %s)\n got %v %v\nwant %v %v", store.MaxLinked, reach, typ, query, total, got, included, want, wantIncluded)
			}
			if len(want) > 0 {
				notEmpty++
			}
		}
		t.Logf("limit %d: %d of %d searches found something", store.MaxLinked, notEmpty, times)
		if notEmpty < times/4 {
			t.Errorf("only %d of %d searches found anything, so this proves little", notEmpty, times)
		}
	}
}
