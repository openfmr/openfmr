package server_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openfmr/openfmr/internal/store"
)

// record is a resource reduced to what the test searches for.
type record struct {
	typ, id string
	values  map[string][]string // by search parameter
	links   map[string][]string // by search parameter: Type/id
	deleted bool
}

func (r *record) json() string {
	o := map[string]any{"resourceType": r.typ, "id": r.id}
	coded := func(codes []string) map[string]any {
		var list []any
		for _, c := range codes {
			list = append(list, map[string]any{"system": "http://a", "code": c})
		}
		return map[string]any{"coding": list}
	}
	one := func(name, field string) {
		if v := r.values[name]; len(v) > 0 {
			o[field] = v[0]
		}
	}
	link := func(name, field string, list bool) {
		var refs []any
		for _, l := range r.links[name] {
			refs = append(refs, map[string]any{"reference": l})
		}
		if len(refs) > 0 && list {
			o[field] = refs
		} else if len(refs) > 0 {
			o[field] = refs[0]
		}
	}
	switch r.typ {
	case "Practitioner", "Patient":
		if v := r.values["family"]; len(v) > 0 {
			o["name"] = []any{map[string]any{"family": v[0]}}
		}
		one("gender", "gender")
		link("general-practitioner", "generalPractitioner", true)
	case "Encounter":
		one("status", "status")
		o["class"] = map[string]any{"code": "AMB"}
		link("subject", "subject", false)
		var list []any
		for _, l := range r.links["practitioner"] {
			list = append(list, map[string]any{"individual": map[string]any{"reference": l}})
		}
		if list != nil {
			o["participant"] = list
		}
	case "Observation":
		one("status", "status")
		o["code"] = coded(r.values["code"])
		link("subject", "subject", false)
		link("encounter", "encounter", false)
		link("performer", "performer", true)
	}
	b, _ := json.Marshal(o)
	return string(b)
}

// rule is a condition: a value of the record itself, or a rule for a linked record.
type rule struct {
	name, modifier string // of the value
	want           []string

	link   string
	types  []string // of the linked record
	back   bool
	linked *rule
}

func (c *rule) query() (name, value string) {
	if c.linked == nil {
		return c.name + c.modifier, strings.Join(c.want, ",")
	}
	name, value = c.linked.query()
	switch {
	case c.back:
		name = "_has:" + c.types[0] + ":" + c.link + ":" + name
	case len(c.types) == 1:
		name = c.link + ":" + c.types[0] + "." + name
	default:
		name = c.link + "." + name
	}
	return name, value
}

func (c *rule) matches(r *record, all []*record) bool {
	if c.linked == nil {
		has := r.values[c.name]
		if c.name == "_id" {
			has = []string{r.id}
		}
		any := slices.ContainsFunc(c.want, func(v string) bool { return slices.Contains(has, v) })
		switch c.modifier {
		case ":not":
			return !any
		case ":missing":
			return (len(has) == 0) == (c.want[0] == "true")
		}
		return any
	}
	return slices.ContainsFunc(all, func(other *record) bool {
		if other.deleted || !slices.Contains(c.types, other.typ) {
			return false
		}
		from, to := r, other
		if c.back {
			from, to = other, r
		}
		links := from.links[c.link]
		if c.link == "patient" {
			links = from.links["subject"]
		}
		return slices.Contains(links, to.typ+"/"+to.id) && c.linked.matches(other, all)
	})
}

var linkNames = []string{"rai", "sharma", "thapa"}

func randomRule(r *rand.Rand, typ string, links int) *rule {
	if links > 0 {
		forward := func(link string, types ...string) *rule {
			next := &rule{link: link, types: types}
			if len(types) > 1 { // only a value that they all have
				next.linked = &rule{name: "family", want: []string{pick(r, linkNames...)}}
			} else {
				next.linked = randomRule(r, types[0], links-1)
			}
			return next
		}
		back := func(from, link string) *rule {
			return &rule{link: link, types: []string{from}, back: true, linked: randomRule(r, from, links-1)}
		}
		switch typ {
		case "Practitioner":
			return pick(r, back("Patient", "general-practitioner"), back("Encounter", "practitioner"), back("Observation", "performer"))
		case "Patient":
			return pick(r, forward("general-practitioner", "Practitioner"), back("Encounter", "patient"),
				back("Observation", "subject"), back("Observation", "patient"), back("Observation", "performer"))
		case "Encounter":
			return pick(r, forward("patient", "Patient"), forward("subject", "Patient"), forward("practitioner", "Practitioner"), back("Observation", "encounter"))
		default:
			return pick(r, forward("patient", "Patient"), forward("subject", "Patient"), forward("encounter", "Encounter"),
				forward("performer", "Patient"), forward("performer", "Practitioner"), forward("performer", "Patient", "Practitioner"))
		}
	}
	var c rule
	switch typ {
	case "Practitioner", "Patient":
		if c = (rule{name: "family", want: []string{pick(r, linkNames...)}}); r.IntN(3) == 0 {
			c.want = append(c.want, pick(r, linkNames...))
		}
		if typ == "Patient" && r.IntN(3) == 0 {
			c = rule{name: "gender", modifier: pick(r, "", ":not"), want: []string{pick(r, "male", "female")}}
		}
		if r.IntN(8) == 0 {
			c = rule{name: "_id", want: []string{fmt.Sprintf("p%d", r.IntN(12)), "d1"}}
		}
	case "Encounter":
		c = rule{name: "status", modifier: pick(r, "", ":not"), want: []string{pick(r, "planned", "finished")}}
	default:
		c = rule{name: "code", modifier: pick(r, "", "", ":not"), want: []string{pick(r, "c1", "c2", "c3", "none")}}
		if r.IntN(3) == 0 {
			c.want = append(c.want, pick(r, "c1", "c4"))
		}
	}
	if r.IntN(8) == 0 && c.name != "_id" {
		c.modifier, c.want = ":missing", []string{pick(r, "true", "false")}
	}
	return &c
}

// linkedRecords saves random records that refer to each other.
func (w *world) linkedRecords(r *rand.Rand, tenant string, count int) (all []*record) {
	maybe := func(list ...string) []string { return list[:r.IntN(len(list)+1)] }
	id := func(typ, letter string, n int) string { return fmt.Sprintf("%s/%s%d", typ, letter, r.IntN(n)) }
	add := func(n int, typ, letter string, fill func(*record)) {
		for i := range n {
			x := &record{typ: typ, id: fmt.Sprintf("%s%d", letter, i), values: map[string][]string{}, links: map[string][]string{}}
			fill(x)
			w.want(w.do("PUT", "/"+tenant+"/fhir/"+typ+"/"+x.id, x.json()), 201)
			all = append(all, x)
		}
	}
	add(4, "Practitioner", "d", func(x *record) { x.values["family"] = maybe(pick(r, linkNames...)) })
	add(12, "Patient", "p", func(x *record) {
		x.values["family"], x.values["gender"] = maybe(pick(r, linkNames...)), maybe(pick(r, "male", "female"))
		x.links["general-practitioner"] = maybe(id("Practitioner", "d", 4), id("Practitioner", "d", 4))
	})
	add(count/4, "Encounter", "e", func(x *record) {
		x.values["status"] = []string{pick(r, "planned", "finished")}
		x.links["subject"], x.links["practitioner"] = maybe(id("Patient", "p", 12)), maybe(id("Practitioner", "d", 4))
	})
	add(count, "Observation", "o", func(x *record) {
		x.values["status"] = []string{"final"}
		x.values["code"] = []string{pick(r, "c1", "c2", "c3"), pick(r, "c4", "c5")}[:1+r.IntN(2)]
		x.links["subject"] = maybe(pick(r, id("Patient", "p", 12), id("Patient", "p", 12), "Group/p1"))
		x.links["encounter"] = maybe(id("Encounter", "e", count/4+3)) // some do not exist
		x.links["performer"] = maybe(id("Patient", "p", 12), id("Practitioner", "d", 4), "Organization/p1")
	})
	return all
}

// TestLinkedSearchMatchesSimpleCheck compares random searches with a simple check in Go.
func TestLinkedSearchMatchesSimpleCheck(t *testing.T) {
	w := start(t)
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 0))
	w.linkedRecords(r, "bb", 20) // may never show up
	all := w.linkedRecords(r, "aa", 120)
	for _, x := range all {
		if (x.typ == "Encounter" || x.typ == "Observation") && r.IntN(10) == 0 || x.typ == "Practitioner" && x.id == "d3" {
			w.want(w.do("DELETE", "/aa/fhir/"+x.typ+"/"+x.id, ""), 204)
			x.deleted = true
		}
	}

	normal := store.MaxLinked
	defer func() { store.MaxLinked = normal }()
	for _, store.MaxLinked = range []int{normal, 5, 0} { // look up all linked records first, some, or none
		notEmpty := 0
		const times = 200
		for range times {
			typ := pick(r, "Practitioner", "Patient", "Encounter", "Observation")
			rules := []*rule{randomRule(r, typ, 1+r.IntN(3))}
			for range r.IntN(3) {
				rules = append(rules, randomRule(r, typ, r.IntN(3)))
			}
			form := url.Values{"_count": {"50"}, "_total": {"accurate"}}
			for _, c := range rules {
				form.Add(c.query())
			}
			want := []string{}
			for _, x := range all {
				if x.typ == typ && !x.deleted && !slices.ContainsFunc(rules, func(c *rule) bool { return !c.matches(x, all) }) {
					want = append(want, x.id)
				}
			}
			got, total := w.searchAll("/aa/fhir/" + typ + "?" + form.Encode())
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) || total != fmt.Sprint(len(want)) {
				query, _ := url.QueryUnescape(form.Encode())
				t.Fatalf("limit %d: %s?%s (total %s)\n got %v\nwant %v", store.MaxLinked, typ, query, total, got, want)
			}
			if len(want) > 0 {
				notEmpty++
			}
		}
		t.Logf("limit %d: %d of %d searches found something", store.MaxLinked, notEmpty, times)
		if notEmpty < times/3 {
			t.Errorf("only %d of %d searches found anything, so this proves little", notEmpty, times)
		}
	}

	// A linked record without a code does not have the code c1.
	w.want(w.do("PUT", "/aa/fhir/Procedure/x", `{"resourceType":"Procedure","id":"x","status":"completed","subject":{"reference":"Patient/p1"}}`), 201)
	for _, store.MaxLinked = range []int{normal, 0} {
		if ids, _ := w.searchAll("/aa/fhir/Patient?_has:Procedure:patient:code:not=c1"); !slices.Equal(ids, []string{"p1"}) {
			t.Errorf("limit %d: found %v, want p1", store.MaxLinked, ids)
		}
	}

	for _, query := range []string{
		"Observation?patient.nothing=x", "Observation?nothing.name=x", "Observation?status.name=x", "Observation?patient:Group.code=x",
		"Observation?patient.family:nothing=x", "Observation?patient.birthdate=x", "Observation?patient.=x", "Observation?patient.family=",
		"Patient?_has:Observation:patient=x", "Patient?_has:Observation:encounter:code=x", "Patient?_has:Nothing:patient:code=x", "Patient?_has:Observation:patient:=x",
		"Patient?_has:Observation:patient:_has:Observation:has-member:_has:Observation:has-member:_has:Observation:has-member:code=x", // too long
		"Observation?derived-from._id=x&focus._id=x",  // could be any type
		"QuestionnaireResponse?questionnaire.title=x", // a web address
		"QuestionnaireResponse?_include=QuestionnaireResponse:questionnaire",
	} {
		w.want(w.do("GET", "/aa/fhir/"+query, ""), 400)
	}
	// Every type that a condition looks at needs permission.
	w.token = w.tokenWith(map[string]any{"scope": "user/Observation.s user/Patient.s"})
	w.want(w.do("GET", "/aa/fhir/Observation?subject:Patient.family=rai", ""), 200)
	w.want(w.do("GET", "/aa/fhir/Observation?encounter.status=finished", ""), 403)
	w.want(w.do("GET", "/aa/fhir/Observation?performer.family=rai", ""), 403)
	w.want(w.do("GET", "/aa/fhir/Patient?_has:Observation:patient:code=c1", ""), 200)
	w.want(w.do("GET", "/aa/fhir/Patient?_has:Observation:patient:encounter.status=finished", ""), 403)
	w.want(w.do("GET", "/aa/fhir/Patient?_has:Encounter:patient:status=finished", ""), 403)
}

// The time limit is for the whole search, because each linked condition needs a query of its own.
func TestSearchTimeLimit(t *testing.T) {
	w := start(t)
	w.create("aa", `,"name":[{"family":"Rai"}]`)
	defer func(normal time.Duration) { store.MaxSearchTime = normal }(store.MaxSearchTime)
	store.MaxSearchTime = time.Nanosecond
	r := w.want(w.do("GET", "/aa/fhir/Observation?patient.family=rai", ""), 503)
	if !strings.Contains(string(r.body), "too-costly") {
		t.Errorf("answer = %s", r.body)
	}
	if n := w.count(`SELECT count(*) FROM audit_event WHERE action = 'search' AND outcome = 'error'`); n != 1 {
		t.Errorf("%d audit records, want 1", n)
	}
}
