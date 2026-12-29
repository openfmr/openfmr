package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/openfmr/openfmr/internal/devlogin"
	"github.com/openfmr/openfmr/internal/store"
)

// team makes a team of tenant aa with these users.
func (w *world) team(name string, rule store.TeamRule, users ...string) {
	w.t.Helper()
	if err := store.SetTeam(w.t.Context(), w.admin, "aa", name, rule); err != nil {
		w.t.Fatal(err)
	}
	var list []store.TeamUser
	for _, u := range users {
		list = append(list, store.TeamUser{Issuer: w.url + "/dev", User: u})
	}
	if len(list) > 0 {
		w.changeTeam(name, store.TeamChange{AddUsers: list})
	}
}

func (w *world) changeTeam(name string, c store.TeamChange) {
	w.t.Helper()
	if err := store.ChangeTeam(w.t.Context(), w.admin, "aa", name, c); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.admin.Exec(w.t.Context(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) save(typ, id, fields string) {
	w.t.Helper()
	if r := w.do("PUT", "/aa/fhir/"+typ+"/"+id, `{"resourceType":"`+typ+`","id":"`+id+`"`+fields+`}`); r.StatusCode > 201 {
		w.t.Fatalf("%s/%s: %d %s", typ, id, r.StatusCode, r.body)
	}
}

// wards saves places, organisations and patients a to e.
func wards(w *world) {
	w.exec(`UPDATE tenant_issuer SET all_patients = false`)
	for _, id := range []string{"w1", "w2"} {
		w.save("Location", id, "")
	}
	for _, id := range []string{"o1", "o2"} {
		w.save("Organization", id, `,"name":"x"`)
	}
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		w.save("Patient", id, "")
	}
}

// reaches checks which patients a user finds, with short lists and with long ones.
func (w *world) reaches(user, want string) {
	w.t.Helper()
	full, normal := w.token, store.MaxLinked
	defer func() { w.token, store.MaxLinked = full, normal }()
	w.token = w.tokenWith(map[string]any{"scope": "user/*.cruds", "sub": user})
	for _, store.MaxLinked = range []int{normal, 0} {
		got := []string{}
		r := w.do("GET", "/aa/fhir/Patient?_count=100", "")
		if r.StatusCode == 200 {
			got, _, _ = w.found("/aa/fhir/Patient")
		} else if r.StatusCode != 403 {
			w.t.Fatalf("status %d: %s", r.StatusCode, r.body)
		}
		if s := strings.ReplaceAll(strings.Join(got, " "), "Patient/", ""); s != want {
			w.t.Errorf("%s reaches %q, want %q (list of up to %d)", user, s, want, store.MaxLinked)
		}
		for _, id := range []string{"a", "b", "c", "d", "e"} {
			if ok := w.do("GET", "/aa/fhir/Patient/"+id, "").StatusCode == 200; ok != slices.Contains(strings.Fields(want), id) {
				w.t.Errorf("%s reads %s: %t", user, id, ok)
			}
		}
	}
}

func visit(patient, status, more string) string {
	return `,"status":"` + status + `","class":{"code":"IMP"},"subject":{"reference":"Patient/` + patient + `"}` + more
}

func at(places ...string) string {
	var list []string
	for _, p := range places {
		id, more, _ := strings.Cut(p, " ")
		list = append(list, `{"location":{"reference":"Location/`+id+`"}`+more+`}`)
	}
	return `,"location":[` + strings.Join(list, ",") + `]`
}

func TestTeamVisits(t *testing.T) {
	w := start(t)
	wards(w)
	w.team("ward 1", store.TeamRule{Visit: []string{"Location/w1"}}, "one")
	w.team("ward 2", store.TeamRule{Visit: []string{"Location/w2", "Organization/o2"}}, "two")
	w.reaches("one", "")
	w.reaches("stranger", "")

	w.save("Encounter", "v", visit("a", "in-progress", at("w1")))
	w.reaches("one", "a")
	w.reaches("two", "")
	// To another ward, with the first one still in the record.
	w.save("Encounter", "v", visit("a", "in-progress", at(`w1 ,"status":"completed"`, `w2 ,"status":"active"`)))
	w.reaches("one", "")
	w.reaches("two", "a")
	w.save("Encounter", "v", visit("a", "in-progress", at(`w1 ,"period":{"end":"2020-01-01"}`, `w2 ,"period":{"end":"2999-01-01"}`)))
	w.reaches("one", "")
	w.reaches("two", "a")
	// Back to the first, which is then there twice.
	w.save("Encounter", "v", visit("a", "in-progress", at("w1", `w2 ,"status":"completed"`, `w1 ,"status":"completed"`)))
	w.reaches("one", "a")
	w.reaches("two", "")
	// The wrong patient.
	w.save("Encounter", "v", visit("b", "in-progress", at("w1")))
	w.reaches("one", "b")
	w.save("Encounter", "v", visit("b", "in-progress", at("w2")))
	w.reaches("one", "")
	for _, status := range []string{"finished", "cancelled", "entered-in-error", "unknown"} {
		w.save("Encounter", "v", visit("b", "planned", at("w1")+`,"serviceProvider":{"reference":"`+w.url+`/aa/fhir/Organization/o2"}`))
		w.reaches("one", "b")
		w.reaches("two", "b")
		w.save("Encounter", "v", visit("b", status, at("w1")))
		w.reaches("one", "")
		w.reaches("two", "")
	}
	w.save("Encounter", "v", visit("b", "arrived", at("w1")))
	w.save("Encounter", "v2", visit("b", "arrived", at("w1")))
	w.want(w.do("DELETE", "/aa/fhir/Encounter/v", ""), 204)
	w.reaches("one", "b") // the other visit
	w.want(w.do("DELETE", "/aa/fhir/Encounter/v2", ""), 204)
	w.reaches("one", "")
	// References that say nothing about this server.
	w.save("Encounter", "v", visit("b", "arrived", `,"location":[{"location":{"reference":"https://other.example.org/Location/w1"}},{"location":{"display":"w1"}}]`))
	w.reaches("one", "")
	w.want(w.bundle("transaction", entry("", "PUT", "Encounter/v", `{"resourceType":"Encounter","id":"v"`+visit("c", "arrived", at("w1"))+`}`)), 200)
	w.reaches("one", "c")
	w.want(w.do("PATCH", "/aa/fhir/Encounter/v", `[{"op":"replace","path":"/status","value":"finished"}]`, "Content-Type: application/json-patch+json"), 200)
	w.reaches("one", "")
}

func TestTeamKeepDays(t *testing.T) {
	w := start(t)
	wards(w)
	w.team("ward", store.TeamRule{Visit: []string{"Location/w1"}, KeepDays: 7}, "one")
	w.team("strict", store.TeamRule{Visit: []string{"Location/w1"}}, "two")
	w.save("Encounter", "v", visit("a", "in-progress", at("w1")))
	w.save("Encounter", "v", visit("a", "finished", at("w1")))
	w.save("Encounter", "moved", visit("b", "in-progress", at("w1")))
	w.save("Encounter", "moved", visit("b", "in-progress", at("w2")))
	w.save("Encounter", "old", visit("c", "finished", at("w1")+`,"period":{"start":"2020-01-01","end":"2020-01-02"}`))
	w.save("Encounter", "wrong", visit("d", "in-progress", at("w1")))
	w.save("Encounter", "wrong", visit("d", "cancelled", at("w1")))
	w.save("Encounter", "late", visit("e", "finished", at("w1")+`,"period":{"end":"2999-01-01"}`))
	w.reaches("one", "a b e")
	w.reaches("two", "")
	// Eight days later. Saving the visit again must not start the days again.
	w.exec(`UPDATE access_link SET ended_at = ended_at - interval '8 days'`)
	w.reaches("one", "")
	w.save("Encounter", "v", visit("a", "finished", at("w1")+`,"reasonCode":[{"text":"x"}]`))
	w.reaches("one", "")
	w.save("Encounter", "v", visit("a", "in-progress", at("w1"))) // it was not over after all
	w.reaches("one", "a")
	w.reaches("two", "a")
}

func TestTeamOrganizations(t *testing.T) {
	w := start(t)
	wards(w)
	w.team("clinic", store.TeamRule{Organization: []string{"Organization/o1"}}, "one", "both")
	w.team("home care", store.TeamRule{CareTeam: []string{"Organization/o1"}}, "two", "both")
	w.save("Patient", "a", `,"managingOrganization":{"reference":"Organization/o1"}`)
	w.save("Patient", "b", `,"managingOrganization":{"reference":"Organization/o2"}`)
	care := func(status, more string) string {
		return `,"status":"` + status + `","subject":{"reference":"Patient/c"}` + more
	}
	const manages = `,"managingOrganization":[{"reference":"Organization/o1"}]`
	w.save("CareTeam", "t", care("active", manages))
	w.reaches("one", "a")
	w.reaches("two", "c")
	w.reaches("both", "a c")
	for _, other := range []string{care("inactive", manages), care("proposed", manages), care("entered-in-error", manages), care("active", ""), care("active", manages+`,"period":{"end":"2020"}`),
		care("active", `,"participant":[{"member":{"reference":"Organization/o1"},"period":{"end":"2020"}}]`)} {
		w.save("CareTeam", "t", other)
		w.reaches("two", "")
		w.save("CareTeam", "t", care("active", `,"participant":[{"member":{"reference":"Organization/o1"}}]`))
		w.reaches("two", "c")
	}
	w.save("Patient", "a", "")
	w.reaches("one", "")

	// Lists of the user and of the team count together. Each change counts from the next request.
	w.changeTeam("clinic", store.TeamChange{AddPatients: []string{"d"}})
	w.allow("one", "e")
	w.reaches("one", "d e")
	w.changeTeam("clinic", store.TeamChange{RemoveUsers: []store.TeamUser{{Issuer: w.url + "/dev", User: "one"}}, RemovePatients: []string{"d"}})
	w.reaches("one", "e")
	w.reaches("both", "c")
	w.team("clinic", store.TeamRule{Organization: []string{"Organization/o2"}})
	w.reaches("both", "b c")
	if err := store.DeleteTeam(t.Context(), w.admin, "aa", "clinic"); err != nil {
		t.Fatal(err)
	}
	w.reaches("both", "c")
	for name, rule := range map[string]store.TeamRule{"": {}, " x": {}, "a": {KeepDays: 366}, "b": {KeepDays: -1}, "c": {Visit: []string{"Location/none"}},
		"d": {Visit: []string{"Patient/a"}}, "e": {Organization: []string{"Location/w1"}}, "f": {CareTeam: []string{"o1"}}} {
		if err := store.SetTeam(t.Context(), w.admin, "aa", name, rule); err == nil {
			t.Errorf("team %q was made", name)
		}
	}
	if n := w.count(`SELECT count(*) FROM access_team`); n != 1 {
		t.Errorf("%d teams, want 1", n)
	}
	// An app for one patient gets no more than the user may see.
	w.token = w.tokenWith(map[string]any{"scope": "patient/*.cruds", "patient": "c", "sub": "two"})
	w.want(w.do("GET", "/aa/fhir/Patient/c", ""), 200)
	w.want(w.do("GET", "/aa/fhir/Patient/a", ""), 404)
	w.token = w.tokenWith(map[string]any{"scope": "patient/*.cruds", "patient": "a", "sub": "two"})
	w.want(w.do("GET", "/aa/fhir/Patient/a", ""), 403)
}

func TestTeamsInToken(t *testing.T) {
	w := start(t)
	wards(w)
	w.team("/ward/1", store.TeamRule{})
	w.changeTeam("/ward/1", store.TeamChange{AddPatients: []string{"a"}})
	w.exec(`UPDATE tenant_issuer SET all_patients = false`)
	full := w.token
	w.token = w.tokenWith(map[string]any{"scope": "system/*.cruds"})
	read := func(groups any, sub string) int {
		t.Helper()
		w.token = w.tokenWith(map[string]any{"scope": "user/*.cruds", "groups": groups, "sub": sub})
		if w.do("GET", "/aa/fhir/Patient/b", "").StatusCode == 200 {
			t.Errorf("%v reads b", groups)
		}
		return w.do("GET", "/aa/fhir/Patient/a", "").StatusCode
	}
	if got := read([]string{"/ward/1"}, "x"); got != 403 {
		t.Errorf("a claim that nobody chose counts: %d", got)
	}
	claim := "groups"
	if err := store.SetIssuer(t.Context(), w.admin, "aa", store.IssuerInfo{Issuer: w.url + "/dev", Audience: devlogin.Audience, TeamClaim: &claim}); err != nil {
		t.Fatal(err)
	}
	for _, groups := range []any{"/ward/1", []string{"/ward/1"}, []any{1, "other", "/ward/1"}} {
		if got := read(groups, "x"); got != 200 {
			t.Errorf("%v: %d", groups, got)
		}
	}
	for _, groups := range []any{nil, "", []string{"other"}, []string{"/WARD/1"}, map[string]any{"/ward/1": true}, []any{[]string{"/ward/1"}}} {
		if got := read(groups, "x"); got != 403 {
			t.Errorf("%v: %d", groups, got)
		}
	}
	w.token = w.tokenWith(map[string]any{"scope": "user/*.cruds", "groups": "/ward/1"})
	w.want(w.do("GET", "/bb/fhir/Patient/a", ""), 403) // another tenant
	// The audit says how they got in.
	if n := w.count(`SELECT count(*) FROM audit_event WHERE outcome = 'success' AND subject = 'x' AND teams = '{/ward/1}'`); n != 3 {
		t.Errorf("%d audit records name the team, want 3", n)
	}
	// Where everybody reaches everything, being listed for a team limits a user, but a group doesn't.
	w.exec(`UPDATE tenant_issuer SET all_patients = true`)
	w.changeTeam("/ward/1", store.TeamChange{AddUsers: []store.TeamUser{{Issuer: w.url + "/dev", User: "listed"}}})
	for sub, status := range map[string]int{"x": 200, "listed": 404} {
		for _, scope := range []string{"user/*.cruds", "system/*.cruds"} {
			w.token = w.tokenWith(map[string]any{"scope": scope, "groups": "/ward/1", "sub": sub})
			w.want(w.do("GET", "/aa/fhir/Patient/a", ""), 200)
			w.want(w.do("GET", "/aa/fhir/Patient/b", ""), status)
		}
	}
	w.token = full
}

func TestTeamNewPatients(t *testing.T) {
	w := start(t)
	wards(w)
	w.team("desk", store.TeamRule{NewPatients: true}, "clerk", "colleague")
	w.team("ward", store.TeamRule{}, "clerk", "nurse")
	as := func(user string) { w.token = w.tokenWith(map[string]any{"scope": "user/*.cruds", "sub": user}) }
	as("nurse")
	w.want(w.do("POST", "/aa/fhir/Patient", patient), 403)
	as("clerk")
	id := w.want(w.do("POST", "/aa/fhir/Patient", patient), 201).json(t)["id"].(string)
	w.want(w.do("PUT", "/aa/fhir/Patient/chosen", `{"resourceType":"Patient","id":"chosen"}`), 404)
	r := w.want(w.bundle("transaction", entry("", "POST", "Observation", observation(pat, "")), entry(pat, "POST", "Patient", patient)), 200)
	if got := statuses(t, r); got != "201 201" {
		t.Errorf("transaction: %s", got)
	}
	// Two patients who already existed, and who are hidden, stay so.
	if found, _, _ := w.found("/aa/fhir/Patient"); len(found) != 2 {
		t.Errorf("the clerk finds %s", found)
	}
	if found, _, _ := w.found("/aa/fhir/Observation"); len(found) != 1 {
		t.Errorf("the clerk finds %s", found)
	}
	as("colleague")
	w.want(w.do("GET", "/aa/fhir/Patient/"+id, ""), 200)
	as("nurse")
	w.want(w.do("GET", "/aa/fhir/Patient/"+id, ""), 404)
	// A patient's own app never registers anybody.
	w.changeTeam("desk", store.TeamChange{AddPatients: []string{"a"}})
	w.token = w.tokenWith(map[string]any{"scope": "patient/*.cruds", "patient": "a", "sub": "clerk"})
	w.want(w.do("POST", "/aa/fhir/Patient", patient), 403)
}

// A member can only change who else gets in, and only for patients whom they reach.
func TestTeamMembersCannotLetThemselvesIn(t *testing.T) {
	w := start(t)
	wards(w)
	w.team("ward", store.TeamRule{Visit: []string{"Location/w1"}, CareTeam: []string{"Organization/o1"}, Organization: []string{"Organization/o1"}}, "one")
	w.save("Encounter", "mine", visit("a", "in-progress", at("w1")))
	w.save("Encounter", "other", visit("b", "in-progress", at("w2")))
	full := w.token
	w.token = w.tokenWith(map[string]any{"scope": "user/*.cruds", "sub": "one"})
	for _, x := range []struct{ method, path, body string }{
		{"POST", "Encounter", `{"resourceType":"Encounter"` + visit("b", "in-progress", at("w1")) + `}`},
		{"PUT", "Encounter/mine", `{"resourceType":"Encounter","id":"mine"` + visit("b", "in-progress", at("w1")) + `}`},
		{"PUT", "Encounter/other", `{"resourceType":"Encounter","id":"other"` + visit("b", "in-progress", at("w1")) + `}`},
		{"PUT", "Patient/b", `{"resourceType":"Patient","id":"b","managingOrganization":{"reference":"Organization/o1"}}`},
		{"POST", "CareTeam", `{"resourceType":"CareTeam","status":"active","subject":{"reference":"Patient/b"},"managingOrganization":[{"reference":"Organization/o1"}]}`},
	} {
		if r := w.do(x.method, "/aa/fhir/"+x.path, x.body); r.StatusCode < 400 {
			t.Errorf("%s %s was allowed: %s", x.method, x.path, r.body)
		}
	}
	w.token = full
	w.reaches("one", "a")
}

// Records from before there were teams get their links from "openfmr migrate".
func TestLinksOfExistingRecords(t *testing.T) {
	w := start(t)
	wards(w)
	w.save("Patient", "a", `,"managingOrganization":{"reference":"Organization/o1"}`)
	w.save("Encounter", "v", visit("b", "in-progress", at("w1")))
	w.save("Encounter", "over", visit("c", "finished", at("w1")))
	w.save("CareTeam", "t", `,"status":"active","subject":{"reference":"Patient/d"},"managingOrganization":[{"reference":"Organization/o2"}]`)
	w.team("ward", store.TeamRule{Visit: []string{"Location/w1"}, KeepDays: 3}, "one")
	const links = `SELECT string_agg(concat_ws(' ', p.id, kind, target, ended_at = 'infinity'), ', ' ORDER BY p.id) FROM access_link l JOIN resource p ON p.rid = l.patient_rid`
	list := func() (s string) {
		if err := w.admin.QueryRow(t.Context(), links).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := list()
	if before != "a organization Organization/o1 t, b visit Location/w1 t, c visit Location/w1 f, d care-team Organization/o2 t" {
		t.Errorf("links: %s", before)
	}
	w.exec(`DELETE FROM access_link`)
	w.exec(`UPDATE resource SET last_updated = last_updated - interval '4 days' WHERE id = 'over'`)
	w.exec(`UPDATE search_param SET status = 'building' WHERE res_type IN ('Patient', 'Encounter', 'CareTeam') AND status = 'active'`)
	if err := store.PrepareSearch(t.Context(), w.admin, w.url, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if after := list(); after != before {
		t.Errorf("links after migrate: %s\nwant %s", after, before)
	}
	w.reaches("one", "b") // the other visit was saved as finished more than three days ago
}
