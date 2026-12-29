package server_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openfmr/openfmr/internal/packages"
	"github.com/openfmr/openfmr/internal/store"
)

func param(typ, code, kind, expression string) string {
	return `{"resourceType":"SearchParameter","url":"http://x/` + typ + `-` + code + `","code":"` + code + `","status":"active","base":["` + typ + `"],"type":"` + kind + `","expression":"` + expression + `"}`
}

const district = `Patient.extension.where(url='http://x/district').value.ofType(CodeableConcept)`

func livesIn(code string) string {
	return `,"extension":[{"url":"http://x/district","valueCodeableConcept":{"coding":[{"system":"urn:d","code":"` + code + `"}]}}]`
}

// prepare does what a running server does by itself.
func (w *world) prepare() {
	w.t.Helper()
	if err := w.db.PrepareOwnSearch(w.t.Context(), w.url); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) finds(path, want string) {
	w.t.Helper()
	matches, included, _ := w.found("/aa/fhir/" + path)
	slices.Sort(matches)
	list := append(matches, included...)
	for i, name := range list {
		_, list[i], _ = strings.Cut(name, "/")
	}
	if got := strings.Join(list, " "); got != want {
		w.t.Errorf("%s finds %q, want %q", path, got, want)
	}
}

func (w *world) statusOf(code string) (status string) {
	w.t.Helper()
	list, err := store.ListOwnSearch(w.t.Context(), w.admin, "aa")
	if err != nil {
		w.t.Fatal(err)
	}
	for _, p := range list {
		if p.Code == code {
			return strings.TrimSuffix(p.Status+": "+p.Problem, ": ")
		}
	}
	return ""
}

func TestOwnSearch(t *testing.T) {
	w := start(t)
	w.save("Patient", "a", livesIn("north"))
	w.save("Patient", "b", livesIn("south")+`,"multipleBirthInteger":3`)
	w.save("Patient", "gone", livesIn("north"))
	w.want(w.do("DELETE", "/aa/fhir/Patient/gone", ""), 204)
	w.save("Observation", "oa", `,"status":"final","code":{"text":"x"},"subject":{"reference":"Patient/a"},"valueInteger":5,"note":[{"text":"Slept Well"}]`)
	w.save("Observation", "ob", `,"status":"final","code":{"text":"x"},"subject":{"reference":"Patient/b"},"valueInteger":7,"issued":"2024-05-01T10:00:00Z"`)
	w.save("Encounter", "e", `,"status":"finished","class":{"code":"AMB"},"subject":{"reference":"Patient/a"},"partOf":{"reference":"Encounter/f"},"length":{"value":2,"unit":"h","system":"http://unitsofmeasure.org","code":"h"}`)
	w.save("Encounter", "f", `,"status":"finished","class":{"code":"AMB"},"subject":{"reference":"Patient/b"}`)
	w.want(w.do("GET", "/aa/fhir/Patient?district=north", ""), 400)

	w.addPackage("aa", "country",
		param("Patient", "district", "token", district),
		param("Patient", "birth-order", "number", "Patient.multipleBirth.ofType(integer)"),
		param("Patient", "gender", "token", "Patient.name.family"), // FHIR's own stays as it is
		param("Observation", "number", "number", "Observation.value.ofType(integer)"),
		param("Observation", "remark", "string", "Observation.note.text"),
		param("Observation", "sent", "date", "Observation.issued"),
		param("Encounter", "whole", "reference", "Encounter.partOf"),
		param("Encounter", "lasted", "quantity", "Encounter.length"),
		param("Encounter", "home", "uri", "Encounter.implicitRules"),
		param("Patient", "odd", "token", "Patient.nothing()"),
		param("Patient", "both", "composite", "Patient"),
	)

	// Records are saved with it at once, but nobody can search before the old ones are ready.
	w.save("Patient", "c", livesIn("north"))
	for _, path := range []string{"Patient?district=north", "Observation?subject:Patient.district=north", "Patient?_has:Observation:patient:number=5", "Encounter?_include=Encounter:whole", "Encounter?patient.district=north"} {
		if r := w.want(w.do("GET", "/aa/fhir/"+path, ""), 400); !strings.Contains(string(r.body), "try again later") {
			t.Errorf("%s: %s", path, r.body)
		}
	}
	w.want(w.do("POST", "/aa/fhir/Patient", `{"resourceType":"Patient"}`, "If-None-Exist: district=north"), 400)
	w.prepare()

	w.finds("Patient?district=north", "a c")
	w.finds("Patient?district=urn:d|south", "b")
	w.finds("Patient?district:missing=true", "")
	w.finds("Patient?birth-order=3", "b")
	w.finds("Patient?birth-order=gt3", "")
	w.finds("Observation?number=gt5", "ob")
	w.finds("Observation?remark=slept", "oa")
	w.finds("Observation?sent=2024-05-01", "ob")
	w.finds("Observation?patient.district=north", "oa")
	w.finds("Patient?_has:Observation:patient:number=7", "b")
	w.finds("Encounter?lasted=2||h", "e")
	w.finds("Encounter?whole=Encounter/f&_include=Encounter:whole", "e f")
	w.finds("Encounter?_id=f&_revinclude=Encounter:whole", "f e")
	w.finds("Encounter?whole:Encounter.patient.district=south", "e")
	w.save("Patient", "f", `,"gender":"female","name":[{"family":"male"}]`)
	w.finds("Patient?gender=female", "f")

	// Later changes are found too.
	w.save("Patient", "a", livesIn("south"))
	w.want(w.do("DELETE", "/aa/fhir/Patient/c", ""), 204)
	w.finds("Patient?district=north", "")
	w.finds("Patient?district=south", "a b")
	w.want(w.do("POST", "/aa/fhir/Patient", `{"resourceType":"Patient"`+livesIn("east")+`}`, "If-None-Exist: district=east"), 201)
	w.want(w.do("POST", "/aa/fhir/Patient", `{"resourceType":"Patient"`+livesIn("east")+`}`, "If-None-Exist: district=east"), 200)

	for code, want := range map[string]string{"district": "ready", "gender": "", "both": "unsupported: the type composite is not supported"} {
		if got := w.statusOf(code); got != want {
			t.Errorf("%s is %q, want %q", code, got, want)
		}
	}
	if got := w.statusOf("odd"); !strings.HasPrefix(got, "unsupported: its expression can't be used") {
		t.Errorf("odd is %q", got)
	}
	w.want(w.do("GET", "/aa/fhir/Patient?odd=1", ""), 400)

	// Other tenants have nothing of it, and only those who may log in see it.
	w.want(w.do("GET", "/bb/fhir/Patient?district=north", ""), 400)
	for tenant, want := range map[string]bool{"aa": true, "bb": false} {
		if got := strings.Contains(string(w.want(w.do("GET", "/"+tenant+"/fhir/metadata", ""), 200).body), "district"); got != want {
			t.Errorf("/metadata of %s shows it: %v", tenant, got)
		}
	}
	if r := w.want(w.do("GET", "/aa/fhir/metadata", "", "Authorization: Bearer x"), 200); strings.Contains(string(r.body), "district") {
		t.Error("/metadata shows the parameters of a tenant to anybody")
	}

	// Without the package, all of it goes.
	id := packages.ID{Name: "country", Version: "1.0.0"}
	const values = `SELECT (SELECT count(*) FROM idx_token) + (SELECT count(*) FROM idx_string) + (SELECT count(*) FROM idx_date) + (SELECT count(*) FROM idx_quantity) + (SELECT count(*) FROM idx_reference)`
	before := w.count(values)
	if err := store.StopPackage(t.Context(), w.admin, "aa", id); err != nil {
		t.Fatal(err)
	}
	w.want(w.do("GET", "/aa/fhir/Patient?district=south", ""), 400)
	w.prepare()
	if n := w.count(`SELECT count(*) FROM tenant_search_param`); n != 0 || w.count(values) >= before {
		t.Errorf("%d parameters are left, and %d values of %d", n, w.count(values), before)
	}
	if n := w.count(`SELECT count(*) FROM idx_token WHERE param_id NOT IN (SELECT param_id FROM search_param)`); n != 0 {
		t.Errorf("%d values are left", n)
	}
	if err := store.UsePackage(t.Context(), w.admin, "aa", id); err != nil {
		t.Fatal(err)
	}
	w.prepare()
	w.finds("Patient?district=south", "a b")
}

// A record that can't be indexed must never be left out silently.
func TestOwnSearchThatFails(t *testing.T) {
	w := start(t)
	long := strings.Repeat("x", 1500)
	w.save("Patient", "a", livesIn("north")+`,"implicitRules":"`+long+`"`)
	w.addPackage("aa", "country", param("Patient", "district", "token", district), param("Patient", "rules", "token", "Patient.implicitRules"))
	w.prepare()
	w.finds("Patient?district=north", "a")
	if got := w.statusOf("rules"); !strings.HasPrefix(got, "failed: a saved record has a value") || strings.Contains(got, "xx") {
		t.Errorf("rules is %q", got)
	}
	w.want(w.do("GET", "/aa/fhir/Patient?rules=x", ""), 400)
	w.save("Patient", "b", `,"implicitRules":"`+long+`"`) // it is not used any more

	w.addPackage("aa", "other", param("Patient", "words", "token", "Patient.language"))
	w.prepare()
	r := w.want(w.do("PUT", "/aa/fhir/Patient/c", `{"resourceType":"Patient","id":"c","language":"`+long+`"}`), 422)
	if strings.Contains(string(r.body), "xx") {
		t.Errorf("the answer repeats the value: %s", r.body)
	}
}

// Callers who may not see a record must not find it with these either.
func TestLimitedOwnSearch(t *testing.T) {
	w := start(t)
	for _, id := range []string{"p1", "p2", "p3"} {
		w.save("Patient", id, livesIn("north"))
	}
	const visit = `,"status":"finished","class":{"code":"AMB"},"subject":{"reference":"Patient/`
	w.save("Encounter", "doc", visit+`p2"}`)
	w.save("Encounter", "e", visit+`p1"},"partOf":{"reference":"Encounter/doc"}`)
	w.addPackage("aa", "country", param("Patient", "district", "token", district), param("Encounter", "whole", "reference", "Encounter.partOf"))
	w.prepare()
	limitedCallers(t, w, func(t *testing.T, many bool) {
		if many {
			w.finds("Patient?district=north", "p1 p3")
		} else {
			w.finds("Patient?district=north", "p1")
		}
		w.finds("Encounter?patient.district=north", "e")
		w.finds("Encounter?whole=Encounter/doc&_include=Encounter:whole", "e")
		w.finds("Encounter?whole:Encounter.patient.district=north", "")
		w.finds("Encounter?_has:Encounter:whole:status=finished", "")
	})
}

// Records that are saved while the old ones are being prepared, by several servers at once.
func TestOwnSearchWhileSaving(t *testing.T) {
	w := start(t)
	const count = 300
	save := func(i int, code string) {
		w.do("PUT", fmt.Sprintf("/aa/fhir/Patient/p%d", i), fmt.Sprintf(`{"resourceType":"Patient","id":"p%d"%s}`, i, livesIn(code)))
	}
	for i := range count {
		save(i, "old")
	}
	var wg, saving sync.WaitGroup
	stop := make(chan struct{})
	for n := range 4 {
		saving.Go(func() {
			for i := n; ; i += 4 {
				select {
				case <-stop:
					return
				default:
					save(i%count, "new")
				}
			}
		})
	}
	w.addPackage("aa", "country", param("Patient", "district", "token", district))
	for range 3 {
		wg.Go(func() {
			for end := time.Now().Add(time.Minute); time.Now().Before(end); {
				if err := w.db.PrepareOwnSearch(t.Context(), w.url); err != nil {
					t.Error(err)
					return
				}
				if w.do("GET", "/aa/fhir/Patient?district=new&_count=1", "").StatusCode == 200 {
					return
				}
			}
			t.Error("it is never ready")
		})
	}
	wg.Wait()
	close(stop)
	saving.Wait()
	const wrong = `SELECT count(*) FROM resource r WHERE res_type = 'Patient' AND
		(SELECT array_agg(i.code) FROM idx_token i WHERE i.rid = r.rid AND i.param_id = (SELECT max(param_id) FROM tenant_search_param))
		IS DISTINCT FROM ARRAY[content #>> '{extension,0,valueCodeableConcept,coding,0,code}']`
	if n := w.count(wrong); n != 0 {
		t.Errorf("%d records have the wrong values", n)
	}
}
