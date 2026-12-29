package server_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/openfmr/openfmr/internal/store"
)

const inNeed = `{"name":"reason","valueString":"unconscious, no papers"}`

func parameters(list ...string) string {
	return `{"resourceType":"Parameters","parameter":[` + strings.Join(list, ",") + `]}`
}

func (w *world) emergency(patient string, status int) reply {
	w.t.Helper()
	return w.want(w.do("POST", "/aa/fhir/Patient/"+patient+"/$emergency-access", parameters(inNeed)), status)
}

// emergencies is what an administrator sees.
func (w *world) emergencies(all bool) []store.EmergencyInfo {
	w.t.Helper()
	list, err := store.ListEmergencies(w.t.Context(), w.admin, "aa", all, "", 100)
	if err != nil {
		w.t.Fatal(err)
	}
	return list
}

func (w *world) as(user string, more ...string) {
	w.t.Helper()
	w.token = w.tokenWith(map[string]any{"scope": "user/*.cruds", "sub": user, "groups": more})
}

func TestEmergencyAccess(t *testing.T) {
	w := start(t)
	full := w.token
	wards(w)
	for _, id := range []string{"a", "b"} {
		w.save("Observation", "o"+id, `,"status":"final","code":{"text":"x"},"subject":{"reference":"Patient/`+id+`"}`)
	}
	w.team("ward", store.TeamRule{}, "nurse")
	w.changeTeam("ward", store.TeamChange{AddPatients: []string{"a"}})

	// Nobody may use it unless their team says so, and the answer doesn't show who is a patient.
	w.as("nurse")
	if x, y := w.emergency("b", 403), w.emergency("nobody", 403); string(x.body) != string(y.body) {
		t.Errorf("the answers differ: %s, %s", x.body, y.body)
	}
	w.team("ward", store.TeamRule{EmergencyHours: 4}, "nurse")

	w.want(w.do("GET", "/aa/fhir/Patient/b", ""), 404)
	var answer struct {
		Parameter []struct {
			Name           string
			ValueInstant   time.Time
			ValueReference struct{ Reference string }
		}
	}
	if err := json.Unmarshal(w.emergency("b", 200).body, &answer); err != nil {
		t.Fatal(err)
	}
	if p := answer.Parameter; len(p) != 2 || p[0].ValueReference.Reference != "Patient/b" || time.Until(p[1].ValueInstant).Round(time.Hour) != 4*time.Hour {
		t.Errorf("the answer is %+v", answer)
	}

	// The patient's records can be used like those of the team, in every way.
	for _, many := range []int{store.MaxLinked, 0} {
		func() {
			defer func(was int) { store.MaxLinked = was }(store.MaxLinked)
			store.MaxLinked = many
			w.want(w.do("GET", "/aa/fhir/Patient/b", ""), 200)
			w.want(w.do("GET", "/aa/fhir/Observation/ob/_history", ""), 200)
			w.want(w.do("GET", "/aa/fhir/Patient/b/$everything", ""), 200)
			w.save("Observation", "ob", `,"status":"amended","code":{"text":"x"},"subject":{"reference":"Patient/b"}`)
			if _, _, total := w.found("/aa/fhir/Observation?_total=accurate"); total != "2" {
				t.Errorf("%s observations are found, want 2", total)
			}
			w.reaches("nurse", "a b")
			w.as("nurse")
			w.want(w.do("GET", "/aa/fhir/Patient/c", ""), 404)
		}()
	}

	// It is only for this user, and doesn't open the patient to an app for one patient.
	w.team("other", store.TeamRule{EmergencyHours: 1}, "doctor")
	w.as("doctor")
	w.want(w.do("GET", "/aa/fhir/Patient/b", ""), 404)
	w.token = w.tokenWith(map[string]any{"scope": "user/*.cruds patient/*.cruds", "sub": "nurse", "patient": "b"})
	w.want(w.do("GET", "/aa/fhir/Patient/b", ""), 403)
	w.token = w.tokenWith(map[string]any{"scope": "user/*.cruds patient/*.cruds", "sub": "nurse", "patient": "a"})
	w.want(w.do("GET", "/aa/fhir/Patient/a", ""), 200)
	w.emergency("b", 403)
	w.token = w.tokenWith(map[string]any{"scope": "user/Observation.rs", "sub": "nurse"}) // it adds nothing to the scopes
	w.emergency("b", 403)
	w.token = full
	w.emergency("b", 403) // reaches everybody anyway

	// The audit marks what was done with it, and only that.
	marked := `SELECT count(*) FROM audit_event WHERE emergency AND action = $1`
	if w.count(marked, "emergency-access") != 1 || w.count(marked, "everything") != 2 || w.count(marked, "update") != 2 {
		t.Error("the audit does not mark the requests")
	}
	w.as("nurse")
	before := w.count(`SELECT count(*) FROM audit_event WHERE emergency`)
	w.want(w.do("GET", "/aa/fhir/Patient/a", ""), 200)
	if n := w.count(`SELECT count(*) FROM audit_event WHERE emergency`); n != before {
		t.Error("the audit marks a request for a patient of the team")
	}
	if n := w.count(`SELECT count(*) FROM audit_event WHERE query LIKE '%papers%'`); n != 0 || strings.Contains(w.logs.String(), "papers") {
		t.Error("the reason is in the audit or in the log")
	}

	// Administrators see it, review it and can end it.
	list := w.emergencies(false)
	if len(list) != 1 || list[0].User != "nurse" || list[0].Patient != "b" || list[0].Reason != "unconscious, no papers" || list[0].Reviewed != nil {
		t.Fatalf("the list is %+v", list)
	}
	change := func(c store.EmergencyChange) {
		t.Helper()
		if err := store.ChangeEmergency(t.Context(), w.admin, "aa", list[0].ID, c); err != nil {
			t.Fatal(err)
		}
	}
	note := "fine"
	change(store.EmergencyChange{Review: &note})
	w.want(w.do("GET", "/aa/fhir/Patient/b", ""), 200) // a review doesn't end it
	if all := w.emergencies(true); len(w.emergencies(false)) != 0 || len(all) != 1 || all[0].Note != "fine" || all[0].Reviewed == nil {
		t.Errorf("after the review: %+v", all)
	}
	change(store.EmergencyChange{End: true})
	w.want(w.do("GET", "/aa/fhir/Patient/b", ""), 404)

	// It ends by itself, and with the membership of the team.
	w.emergency("b", 200)
	w.want(w.do("GET", "/aa/fhir/Patient/b", ""), 200)
	w.exec(`UPDATE access_emergency SET ends_at = now()`)
	w.want(w.do("GET", "/aa/fhir/Patient/b", ""), 404)
	w.emergency("b", 200)
	w.changeTeam("ward", store.TeamChange{RemoveUsers: []store.TeamUser{{Issuer: w.url + "/dev", User: "nurse"}}})
	w.want(w.do("GET", "/aa/fhir/Patient/b", ""), 404)

	// A team from the token works too.
	w.exec(`UPDATE tenant_issuer SET team_claim = 'groups'`)
	w.as("guest", "ward")
	w.want(w.do("GET", "/aa/fhir/Patient/c", ""), 404)
	w.emergency("c", 200)
	w.want(w.do("GET", "/aa/fhir/Patient/c", ""), 200)
	w.as("guest")
	w.want(w.do("GET", "/aa/fhir/Patient/c", ""), 403)
}

func TestEmergencyByIdentifier(t *testing.T) {
	w := start(t)
	wards(w)
	number := func(system, value string) string {
		return `,"identifier":[{"system":"` + system + `","value":"` + value + `"}]`
	}
	w.save("Patient", "a", number("urn:card", "1001"))
	w.save("Patient", "b", number("urn:card", "a|b,c$d"))
	w.save("Patient", "c", number("urn:card", "7"))
	w.save("Patient", "d", number("urn:other", "7"))
	w.team("ward", store.TeamRule{EmergencyHours: 1}, "nurse")
	w.as("nurse")
	ask := func(status int, list ...string) reply {
		t.Helper()
		return w.want(w.do("POST", "/aa/fhir/Patient/$emergency-access", parameters(list...)), status)
	}
	card := func(system, value string) string {
		return `{"name":"identifier","valueIdentifier":{"system":"` + system + `","value":"` + value + `"}}`
	}
	const anyCard = `{"name":"identifier","valueIdentifier":{"value":"7"}}`
	for value, id := range map[string]string{"1001": "a", "a|b,c$d": "b"} {
		if r := ask(200, inNeed, card("urn:card", value)); !strings.Contains(string(r.body), `"Patient/`+id+`"`) {
			t.Errorf("%s: %s", value, r.body)
		}
		w.want(w.do("GET", "/aa/fhir/Patient/"+id, ""), 200)
	}
	ask(404, inNeed, card("urn:card", "1002"))
	ask(412, inNeed, anyCard)
	w.want(w.do("GET", "/aa/fhir/Patient/c", ""), 404)

	for _, list := range [][]string{
		{card("urn:card", "1001")}, {inNeed}, {inNeed, inNeed, card("urn:card", "1001")}, {inNeed, card("urn:card", "")},
		{`{"name":"reason","valueString":"  "}`, card("urn:card", "1001")}, {inNeed, card("urn:card", "1001"), `{"name":"hours","valueInteger":9}`},
		{`{"name":"reason","valueString":"` + strings.Repeat("x", 501) + `"}`, card("urn:card", "1001")},
	} {
		if r := w.do("POST", "/aa/fhir/Patient/$emergency-access", parameters(list...)); r.StatusCode != 400 && r.StatusCode != 422 {
			t.Errorf("%v: status %d: %s", list, r.StatusCode, r.body)
		}
	}
	w.want(w.do("POST", "/aa/fhir/Patient/a/$emergency-access", parameters(inNeed, card("urn:card", "1001"))), 400)
	w.want(w.do("GET", "/aa/fhir/Patient/a/$emergency-access", ""), 405)
	w.want(w.do("POST", "/aa/fhir/Observation/a/$emergency-access", parameters(inNeed)), 404)
	if got := statuses(t, w.bundle("batch", entry("", "POST", "Patient/a/$emergency-access", parameters(inNeed)))); got != "400" {
		t.Errorf("in a Bundle: %s", got)
	}

	// Asking for patients who don't exist counts too, so nobody can go through all numbers.
	defer func(was int) { store.MaxEmergencies = was }(store.MaxEmergencies)
	store.MaxEmergencies = 6 // four until now
	ask(404, inNeed, card("urn:card", "1003"))
	ask(200, inNeed, card("urn:card", "1001"))
	for range 3 {
		ask(429, inNeed, card("urn:card", "1001"))
	}
	w.exec(`UPDATE audit_event SET occurred_at = occurred_at - interval '25 hours' WHERE query LIKE 'result=%'`)
	ask(200, inNeed, card("urn:card", "1001")) // those that were refused don't count
}

func TestEmergencyLimitAtOnce(t *testing.T) {
	w := start(t)
	wards(w)
	w.team("ward", store.TeamRule{EmergencyHours: 1}, "nurse")
	w.as("nurse")
	defer func(was int) { store.MaxEmergencies = was }(store.MaxEmergencies)
	store.MaxEmergencies = 5
	codes := make(chan int, 20)
	for range cap(codes) {
		go func() { codes <- w.do("POST", "/aa/fhir/Patient/b/$emergency-access", parameters(inNeed)).StatusCode }()
	}
	got := map[int]int{}
	for range cap(codes) {
		got[<-codes]++
	}
	if fmt.Sprint(got) != "map[200:5 429:15]" {
		t.Errorf("answers: %v", got)
	}
}
