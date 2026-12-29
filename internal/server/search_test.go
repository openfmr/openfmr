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

	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/store"
	"github.com/openfmr/openfmr/internal/testdb"
)

// The tests in this file work out the right answer for random searches with simple rules that
// share no code with the engine, and compare every page of the server's answer with it.

type coding struct{ system, code string }

// obs describes an observation in a form that is easy to check conditions on.
type obs struct {
	id         string
	number     int // creation order
	updated    time.Time
	deleted    bool
	subject    string // such as Patient/p1, or empty
	codes      []coding
	components []coding
	measured   []int // the value of each component in tenths, or none
	from, to   int   // days since day; to is not included; none and forever are special
	value      int   // in tenths
	comparator string
	unit       string // empty when there is no value
	status     string
	text       string
}

const (
	none    = -1 << 30
	forever = 1 << 30
)

var day = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

func onDay(n int) string { return day.AddDate(0, 0, n).Format("2006-01-02") }

func pick[T any](r *rand.Rand, list ...T) T { return list[r.IntN(len(list))] }

func randomObs(r *rand.Rand, id string) obs {
	o := obs{id: id, status: pick(r, "final", "final", "amended", "preliminary"), from: none}
	o.subject = pick(r, "Patient/p1", "Patient/p1", "Patient/p2", "Patient/p3", "Group/p1", "")
	for range r.IntN(4) {
		o.codes = append(o.codes, coding{pick(r, "http://a", "http://a", "http://b", ""), pick(r, "x", "y", "z")})
	}
	for range r.IntN(3) {
		// Never the same as one of the main codes: FHIR forbids that when there is a value.
		o.components = append(o.components, pick(r, coding{"http://a", "c"}, coding{"http://c", "x"}, coding{"http://c", "y"}))
		o.measured = append(o.measured, pick(r, none, 10, 50, 100))
	}
	switch r.IntN(6) {
	case 0: // no date
	case 1: // a long period
		o.from = r.IntN(300)
		o.to = o.from + 3 + r.IntN(200)
	case 2: // open at one end
		o.from, o.to = -forever, r.IntN(300)
		if r.IntN(2) == 0 {
			o.from, o.to = r.IntN(300), forever
		}
	default:
		o.from = r.IntN(300)
		o.to = o.from + 1
	}
	if r.IntN(3) > 0 {
		o.value, o.unit = r.IntN(200)-40, pick(r, "mg", "kg")
		o.comparator = pick(r, "", "", "", "", "<", ">")
	} else {
		o.text = pick(r, "Négative", "negative result", "Positive", "50% done", "नकारात्मक")
	}
	return o
}

func (o obs) json() string {
	codings := func(list []coding) (out []any) {
		for _, c := range list {
			x := map[string]any{"code": c.code}
			if c.system != "" {
				x["system"] = c.system
			}
			out = append(out, x)
		}
		return out
	}
	m := map[string]any{"resourceType": "Observation", "id": o.id, "status": o.status}
	code := map[string]any{"text": "test"}
	if len(o.codes) > 0 {
		code["coding"] = codings(o.codes)
	}
	m["code"] = code
	if o.subject != "" {
		m["subject"] = map[string]any{"reference": o.subject}
	}
	var components []any
	for i, c := range codings(o.components) {
		component := map[string]any{"code": map[string]any{"coding": []any{c}}}
		if o.measured[i] != none {
			component["valueQuantity"] = map[string]any{"value": json.Number(tenths(o.measured[i])), "system": "http://units", "code": "mg"}
		}
		components = append(components, component)
	}
	if components != nil {
		m["component"] = components
	}
	switch {
	case o.from == none:
	case o.to == o.from+1:
		m["effectiveDateTime"] = onDay(o.from)
	default:
		p := map[string]any{}
		if o.from != -forever {
			p["start"] = onDay(o.from)
		}
		if o.to != forever {
			p["end"] = onDay(o.to - 1)
		}
		m["effectivePeriod"] = p
	}
	if o.unit != "" {
		q := map[string]any{"value": json.Number(tenths(o.value)), "system": "http://units", "code": o.unit}
		if o.comparator != "" {
			q["comparator"] = o.comparator
		}
		m["valueQuantity"] = q
	} else {
		m["valueString"] = o.text
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func tenths(n int) string {
	sign := ""
	if n < 0 {
		sign, n = "-", -n
	}
	return fmt.Sprintf("%s%d.%d", sign, n/10, n%10)
}

type condition struct {
	query   string // name=value, not yet encoded
	matches func(obs) bool
}

func has(list []coding, system *string, code string) bool {
	return slices.ContainsFunc(list, func(c coding) bool { return c.code == code && (system == nil || *system == c.system) })
}

func randomCondition(r *rand.Rand, all []obs) condition {
	switch r.IntN(15) {
	case 0, 1: // code
		var texts []string
		var tests []func(obs) bool
		for range pick(r, 1, 1, 1, 2, 3) {
			code := pick(r, "x", "y", "z", "c")
			system := pick(r, nil, nil, ptr("http://a"), ptr("http://b"), ptr(""), ptr("http://unused"))
			text := code
			if system != nil {
				text = *system + "|" + code
			}
			texts = append(texts, text)
			tests = append(tests, func(o obs) bool { return has(o.codes, system, code) })
		}
		any := func(o obs) bool { return slices.ContainsFunc(tests, func(f func(obs) bool) bool { return f(o) }) }
		if r.IntN(5) == 0 {
			return condition{"code:not=" + strings.Join(texts, ","), func(o obs) bool { return !any(o) }}
		}
		return condition{"code=" + strings.Join(texts, ","), any}
	case 2:
		return pick(r,
			condition{"code=http://a|", func(o obs) bool {
				return slices.ContainsFunc(o.codes, func(c coding) bool { return c.system == "http://a" })
			}},
			condition{"code:missing=true", func(o obs) bool { return len(o.codes) == 0 }},
			condition{"date:missing=true", func(o obs) bool { return o.from == none }},
			condition{"date:missing=false", func(o obs) bool { return o.from != none }},
			condition{"value-quantity:missing=true", func(o obs) bool { return o.unit == "" }},
			condition{"patient:missing=true", func(o obs) bool { return !strings.HasPrefix(o.subject, "Patient/") }},
			condition{"subject:missing=true", func(o obs) bool { return o.subject == "" }},
			condition{"combo-code:missing=true", func(o obs) bool { return len(o.codes)+len(o.components) == 0 }},
		)
	case 3, 4: // patient
		p := pick(r, "p1", "p1", "p2", "p3", "nobody")
		is := func(want ...string) func(obs) bool {
			return func(o obs) bool { return slices.Contains(want, o.subject) }
		}
		return pick(r,
			condition{"patient=" + p, is("Patient/" + p)},
			condition{"patient=Patient/" + p, is("Patient/" + p)},
			condition{"subject:Patient=" + p, is("Patient/" + p)},
			condition{"subject=BASE/Patient/" + p, is("Patient/" + p)},
			condition{"subject=" + p, is("Patient/"+p, "Group/"+p)},
			condition{"subject=Group/" + p, is("Group/" + p)},
			condition{"patient=p2," + p, is("Patient/p2", "Patient/"+p)},
			condition{"subject=Group/p1,Patient/" + p, is("Group/p1", "Patient/"+p)},
		)
	case 5, 6, 7: // date
		from := r.IntN(320) - 10
		to, text := from+1, onDay(from)
		if r.IntN(3) == 0 { // a whole month
			first := day.AddDate(0, r.IntN(12), 0)
			from, to = int(first.Sub(day).Hours()/24), int(first.AddDate(0, 1, 0).Sub(day).Hours()/24)
			text = first.Format("2006-01")
		}
		op := pick(r, "", "eq", "ne", "gt", "ge", "lt", "le", "sa", "eb", "ap")
		gap := time.Since(day.AddDate(0, 0, from)).Hours() / 24 / 10
		return condition{"date=" + op + text, func(o obs) bool {
			inside := o.from >= from && o.to <= to
			switch {
			case o.from == none:
				return false
			case op == "ne":
				return !inside
			case op == "gt":
				return o.to > to
			case op == "ge":
				return o.to > to || inside
			case op == "lt":
				return o.from < from
			case op == "le":
				return o.from < from || inside
			case op == "sa":
				return o.from >= to
			case op == "eb":
				return o.to <= from
			case op == "ap":
				return float64(o.from) < float64(to)+gap && float64(o.to) > float64(from)-gap
			}
			return inside
		}}
	case 8, 9: // value, in hundredths to be able to express half of a tenth
		n := r.IntN(220) - 50
		text, half := tenths(n), 5
		if r.IntN(3) == 0 {
			n = n / 10 * 10
			text, half = fmt.Sprint(n/10), 50
		}
		op := pick(r, "", "ne", "gt", "ge", "lt", "le", "sa", "eb", "ap")
		unit := pick(r, "", "mg", "kg")
		if unit != "" {
			text += "|" + pick(r, "", "http://units") + "|" + unit
		}
		return condition{"value-quantity=" + op + text, func(o obs) bool {
			if o.unit == "" || unit != "" && o.unit != unit {
				return false
			}
			low, high, v := o.value*10, o.value*10, n*10
			if o.comparator == "<" {
				low = -forever
			} else if o.comparator == ">" {
				high = forever
			}
			inside := low >= v-half && high < v+half
			switch op {
			case "ne":
				return !inside
			case "gt":
				return high > v
			case "ge":
				return high >= v
			case "lt":
				return low < v
			case "le":
				return low <= v
			case "sa":
				return low > v
			case "eb":
				return high < v
			case "ap":
				tenth := max(v, -v) / 10
				return low <= v+tenth && high >= v-tenth
			}
			return inside
		}}
	case 10:
		s := pick(r, "final", "amended")
		return pick(r,
			condition{"status=" + s, func(o obs) bool { return o.status == s }},
			condition{"status:not=" + s, func(o obs) bool { return o.status != s }},
			condition{"status=preliminary," + s, func(o obs) bool { return o.status == s || o.status == "preliminary" }},
		)
	case 11:
		c := pick(r, "x", "c")
		return pick(r,
			condition{"component-code=" + c, func(o obs) bool { return has(o.components, nil, c) }},
			condition{"combo-code=http://a|" + c, func(o obs) bool {
				return has(o.components, ptr("http://a"), c) || has(o.codes, ptr("http://a"), c)
			}},
			condition{"combo-code:not=" + c, func(o obs) bool { return !has(o.components, nil, c) && !has(o.codes, nil, c) }},
		)
	case 12, 13: // two values in one
		var texts []string
		var tests []func(obs) bool
		name := pick(r, "code-value-quantity", "component-code-value-quantity", "combo-code-value-quantity")
		for range pick(r, 1, 1, 2, 3) {
			code := pick(r, "x", "y", "c")
			system := pick(r, nil, nil, ptr("http://a"), ptr("http://c"), ptr("http://unused"))
			n := pick(r, 0, 10, 50, 100)
			text := code + "$gt" + tenths(n)
			if system != nil {
				text = *system + "|" + text
			}
			texts = append(texts, text)
			tests = append(tests, func(o obs) bool {
				if name != "component-code-value-quantity" && has(o.codes, system, code) && o.unit != "" && (o.value > n || o.comparator == ">") {
					return true
				}
				for i, c := range o.components {
					if name != "code-value-quantity" && has([]coding{c}, system, code) && o.measured[i] > n {
						return true
					}
				}
				return false
			})
		}
		return condition{name + "=" + strings.Join(texts, ","), func(o obs) bool {
			return slices.ContainsFunc(tests, func(f func(obs) bool) bool { return f(o) })
		}}
	default:
		one, two := pick(r, all...), pick(r, all...)
		return pick(r,
			condition{"value-string=NEGAT", func(o obs) bool { return o.text == "Négative" || o.text == "negative result" }},
			condition{"value-string:exact=Négative", func(o obs) bool { return o.text == "Négative" }},
			condition{"value-string:contains=0%", func(o obs) bool { return o.text == "50% done" }},
			condition{"value-string=नकारा", func(o obs) bool { return o.text == "नकारात्मक" }},
			condition{"_id=" + one.id + "," + two.id, func(o obs) bool { return o.id == one.id || o.id == two.id }},
			condition{"_lastUpdated=gt" + one.updated.Format("2006-01-02T15:04:05.000Z07:00"), func(o obs) bool { return o.updated.After(one.updated) }},
		)
	}
}

func ptr[T any](v T) *T { return &v }

// expected returns the ids that match, in order.
func expected(all []obs, conditions []condition, sort string) []string {
	var found []obs
	for _, o := range all {
		if !o.deleted && !slices.ContainsFunc(conditions, func(c condition) bool { return !c.matches(o) }) {
			found = append(found, o)
		}
	}
	slices.SortFunc(found, func(a, b obs) int {
		sign := -1
		if !strings.HasPrefix(sort, "-") {
			sign = 1
		}
		if strings.HasSuffix(sort, "date") {
			if (a.from == none) != (b.from == none) { // undated last, both ways
				if a.from == none {
					return 1
				}
				return -1
			}
			if a.from != none && a.to != b.to {
				return sign * (a.to - b.to)
			}
		} else if c := a.updated.Compare(b.updated); c != 0 {
			return sign * c
		}
		return sign * (a.number - b.number)
	})
	ids := []string{}
	for _, o := range found {
		ids = append(ids, o.id)
	}
	return ids
}

// searchAll follows the links from page to page and returns all ids and the total.
func (w *world) searchAll(path string) (ids []string, total string) {
	w.t.Helper()
	ids = []string{}
	for pages := 0; path != ""; pages++ {
		if pages > 1000 {
			w.t.Fatal("the pages never end")
		}
		b := w.want(w.do("GET", path, ""), 200).json(w.t)
		path = ""
		total = fmt.Sprint(b["total"])
		for _, l := range b["link"].([]any) {
			if l := l.(map[string]any); l["relation"] == "next" {
				path = strings.TrimPrefix(l["url"].(string), w.url)
			}
		}
		entries, _ := b["entry"].([]any)
		if len(entries) == 0 && path != "" {
			w.t.Fatal("an empty page has a next page")
		}
		for _, e := range entries {
			ids = append(ids, e.(map[string]any)["resource"].(map[string]any)["id"].(string))
		}
	}
	return ids, total
}

func (w *world) put(tenant string, o *obs) {
	w.t.Helper()
	r := w.do("PUT", "/"+tenant+"/fhir/Observation/"+o.id, o.json())
	if r.StatusCode != 200 && r.StatusCode != 201 {
		w.t.Fatalf("status %d: %s\n%s", r.StatusCode, r.body, o.json())
	}
	at, err := time.Parse(time.RFC3339Nano, r.json(w.t)["meta"].(map[string]any)["lastUpdated"].(string))
	if err != nil {
		w.t.Fatal(err)
	}
	o.updated = at
}

func TestSearchMatchesSimpleCheck(t *testing.T) {
	w := start(t)
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 0))
	for _, tenant := range []string{"aa", "bb"} {
		for _, p := range []string{"p1", "p2", "p3"} {
			w.want(w.do("PUT", "/"+tenant+"/fhir/Patient/"+p, `{"resourceType":"Patient","id":"`+p+`"}`), 201)
		}
	}
	// The other tenant has the same patients and codes. None of it may ever show up.
	for i := range 30 {
		o := randomObs(r, fmt.Sprintf("other%d", i))
		w.put("bb", &o)
	}
	var all []obs
	for i := range 350 {
		o := randomObs(r, fmt.Sprintf("o%d", i))
		o.number = i
		w.put("aa", &o)
		all = append(all, o)
	}
	for range 100 { // replace some
		i := r.IntN(len(all))
		o := randomObs(r, all[i].id)
		o.number = all[i].number
		w.put("aa", &o)
		all[i] = o
	}
	for range 30 { // delete some
		i := r.IntN(len(all))
		w.want(w.do("DELETE", "/aa/fhir/Observation/"+all[i].id, ""), 204)
		all[i].deleted = true
	}

	check := func(times int) {
		t.Helper()
		notEmpty := 0
		for range times {
			var conditions []condition
			form := url.Values{"_total": {"accurate"}, "_count": {fmt.Sprint(pick(r, 7, 20, 50, 100))}}
			for range r.IntN(4) {
				c := randomCondition(r, all)
				conditions = append(conditions, c)
				name, value, _ := strings.Cut(c.query, "=")
				form.Add(name, strings.Replace(value, "BASE", w.url+"/aa/fhir", 1))
			}
			sort := pick(r, "", "-date", "date", "_lastUpdated", "-_lastUpdated")
			if sort != "" {
				form.Set("_sort", sort)
			} else {
				sort = "-date"
			}
			want := expected(all, conditions, sort)
			got, total := w.searchAll("/aa/fhir/Observation?" + form.Encode())
			if !slices.Equal(got, want) || total != fmt.Sprint(len(want)) {
				query, _ := url.QueryUnescape(form.Encode())
				t.Errorf("%s (total %s)\n got %v\nwant %v", query, total, got, want)
				for _, o := range all {
					if slices.Contains(got, o.id) != slices.Contains(want, o.id) {
						t.Logf("for example: %s", o.json())
						break
					}
				}
				if t.Failed() {
					return
				}
			}
			if len(want) > 0 {
				notEmpty++
			}
		}
		if notEmpty < times/3 {
			t.Errorf("only %d of %d searches found anything, so this proves little", notEmpty, times)
		}
	}
	check(300)
	if t.Failed() {
		return
	}

	// Lose every search value, and build them again from the resources.
	for _, sql := range []string{
		`UPDATE resource SET s_patient = NULL, s_system = NULL, s_code = NULL, s_start = NULL, s_end = NULL, s_wide = false, s_low = NULL, s_high = NULL`,
		`DELETE FROM resource_extra_code`, `DELETE FROM resource_compartment`, `DELETE FROM idx_token`, `DELETE FROM idx_string`,
		`DELETE FROM idx_date`, `DELETE FROM idx_quantity`, `DELETE FROM idx_reference`, `DELETE FROM idx_uri`,
		`UPDATE search_param SET status = 'building'`,
	} {
		if _, err := w.admin.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	ownerURL := strings.Replace(w.admin.Config().ConnString(), "postgres:test@", database.OwnerRole+":test@", 1)
	appURL := strings.Replace(ownerURL, database.OwnerRole, database.AppRole, 1)
	if db, err := store.Open(t.Context(), appURL); err == nil {
		db.Close()
		t.Error("the server starts while the search index is not complete")
	}
	if err := store.PrepareSearch(t.Context(), testdb.Connect(t, ownerURL), w.url, func(string) {}); err != nil {
		t.Fatal(err)
	}
	check(100)
}

func TestPatientSearch(t *testing.T) {
	w := start(t)
	for _, p := range []string{
		`"id":"a","active":true,"gender":"female","birthDate":"1980-05","name":[{"family":"García López","given":["María","José"]}],
			"identifier":[{"system":"http://mrn","value":"M-1"}],"telecom":[{"system":"email","value":"Maria@Example.org"},{"system":"phone","value":"+977 1"}],
			"address":[{"city":"Kathmandu","country":"NP"}],"meta":{"tag":[{"system":"http://t","code":"vip"}],"profile":["http://profile/1"]}`,
		`"id":"b","gender":"male","birthDate":"1980-05-20","name":[{"text":"सीता देवी"}],"deceasedBoolean":true,
			"identifier":[{"system":"http://other","value":"M-1"}],"managingOrganization":{"reference":"Organization/o1"},"link":[{"type":"refer","other":{"reference":"Patient/a"}}]`,
		`"id":"c","name":[{"family":"Garland"}],"deceasedDateTime":"2020-01-01","generalPractitioner":[{"reference":"https://else.example/Practitioner/1"}]`,
	} {
		id := p[6:7]
		w.want(w.do("PUT", "/aa/fhir/Patient/"+id, `{"resourceType":"Patient",`+p+`}`), 201)
	}
	for query, want := range map[string]string{
		"":                              "a b c",
		"name=garcia":                   "a",
		"name=GAR":                      "a c",
		"name=gar&given=jose":           "a",
		"family:contains=pez":           "a",
		"family:exact=García López":     "a",
		"family:exact=Garcia Lopez":     "",
		"name=सीता":                     "b",
		"identifier=M-1":                "a b",
		"identifier=http://mrn|M-1":     "a",
		"identifier=http://nowhere|M-1": "",
		"identifier:not=http://mrn|M-1": "b c",
		"email=maria@example.org":       "a",
		"phone=maria@example.org":       "",
		"gender=female,male":            "a b",
		"gender:missing=true":           "c",
		"active=true":                   "a",
		"birthdate=1980":                "a b",
		"birthdate=1980-05-20":          "b",
		"birthdate=ge1980-05-20":        "a b", // May may include later days
		"birthdate=gt1980-05-20":        "a",
		"birthdate=sa1980-05-19":        "b",
		"deceased=true":                 "b c",
		"deceased=false":                "a",
		"death-date=2020-01":            "c",
		"address=np":                    "a",
		"address-city=kath":             "a",
		"organization=o1":               "b",
		"organization=Organization/o1":  "b",
		"link=a":                        "b",
		"link=Patient/a":                "b",
		"general-practitioner=https://else.example/Practitioner/1": "c",
		"_tag=vip":                  "a",
		"_profile=http://profile/1": "a",
		"_id=a,c,none":              "a c",
	} {
		name, value, _ := strings.Cut(query, "=")
		q := name + "=" + url.QueryEscape(value) + "&_sort=_lastUpdated"
		if query == "name=gar&given=jose" {
			q = query
		} else if query == "" {
			q = "_sort=_lastUpdated"
		}
		if ids, _ := w.searchAll("/aa/fhir/Patient?" + q); strings.Join(ids, " ") != want {
			t.Errorf("%s = %v, want %s", query, ids, want)
		}
	}

	// The same search in a form, which keeps names out of web addresses.
	r := w.want(w.do("POST", "/aa/fhir/Patient/_search?_count=5", "name=garcia", "Content-Type: application/x-www-form-urlencoded"), 200)
	if entries := r.json(t)["entry"].([]any); len(entries) != 1 {
		t.Errorf("POST found %d", len(entries))
	}
	w.want(w.do("POST", "/aa/fhir/Patient/_search", "{}"), 415)
	r = w.want(w.do("GET", "/aa/fhir/Patient?_summary=count&name=gar", ""), 200)
	if b := r.json(t); fmt.Sprint(b["total"]) != "2" || b["entry"] != nil {
		t.Errorf("count = %s", r.body)
	}
	for _, query := range []string{"nmae=x", "name:text=x", "_sort=name", "_cursor=" + url.QueryEscape("YSB4"), "_cursor=bm9uZSA"} {
		if r := w.do("GET", "/aa/fhir/Patient?"+query, ""); r.StatusCode != 400 || r.json(t)["resourceType"] != "OperationOutcome" {
			t.Errorf("%s: status %d, %s", query, r.StatusCode, r.body)
		}
	}
}

func TestIncludeAndAudit(t *testing.T) {
	w := start(t)
	for _, p := range []string{"p1", "p2", "p3"} {
		w.want(w.do("PUT", "/aa/fhir/Patient/"+p, `{"resourceType":"Patient","id":"`+p+`"}`), 201)
	}
	r := rand.New(rand.NewPCG(1, 1))
	for i, p := range []string{"p1", "p1", "p2"} {
		o := randomObs(r, fmt.Sprintf("o%d", i))
		o.subject, o.codes = "Patient/"+p, []coding{{"", "x"}}
		w.put("aa", &o)
	}
	modes := func(path string) (match, include int) {
		t.Helper()
		for _, e := range w.want(w.do("GET", path, ""), 200).json(t)["entry"].([]any) {
			if e.(map[string]any)["search"].(map[string]any)["mode"] == "match" {
				match++
			} else {
				include++
			}
		}
		return match, include
	}
	if m, i := modes("/aa/fhir/Observation?code=x&_include=Observation:patient"); m != 3 || i != 2 {
		t.Errorf("_include: %d matches, %d included; want 3, 2", m, i)
	}
	// The audit record must name every patient that was shown, and say what was searched for.
	if n := w.count(`SELECT count(DISTINCT patient_id) FROM audit_patient JOIN audit_event USING (audit_id)
		WHERE action = 'search' AND query = '_include=Observation%3Apatient&code=x'`); n != 2 {
		t.Errorf("audit names %d patients, want 2", n)
	}
	if m, i := modes("/aa/fhir/Patient?_id=p1,p3&_revinclude=Observation:subject"); m != 2 || i != 2 {
		t.Errorf("_revinclude: %d matches, %d included; want 2, 2", m, i)
	}
	if n := w.count(`SELECT count(*) FROM resource_compartment c JOIN resource p ON p.rid = c.patient_rid AND p.tenant_id = c.tenant_id WHERE p.id = 'p1'`); n != 3 {
		t.Errorf("patient p1 has %d records, want 3 including itself", n)
	}

	full := w.token
	w.token = w.tokenWith(map[string]any{"scope": "user/Observation.s"})
	w.want(w.do("GET", "/aa/fhir/Observation?code=x", ""), 200)
	w.want(w.do("GET", "/aa/fhir/Observation?code=x&_include=Observation:patient", ""), 403)
	w.want(w.do("GET", "/aa/fhir/Patient", ""), 403)
	w.want(w.do("GET", "/aa/fhir/Observation/o1", ""), 403)
	w.token = w.tokenWith(map[string]any{"scope": "user/Observation.r"})
	w.want(w.do("GET", "/aa/fhir/Observation?code=x", ""), 403)
	w.token = full
}

// Every resource type works the same way, so a few very different ones are enough here.
func TestOtherTypes(t *testing.T) {
	w := start(t)
	patient := w.create("aa", "")
	for typ, fields := range map[string]string{
		"Encounter":    `"status":"finished","class":{"code":"AMB"},"subject":{"reference":"Patient/` + patient + `"}`,
		"Organization": `"name":"Clinic"`,
		"Medication":   `"code":{"text":"x"},"meta":{"tag":[{"code":"t"}]}`,
		"Bundle":       `"type":"document","timestamp":"2026-01-01T00:00:00Z","identifier":{"system":"http://x","value":"1"},"entry":[{"fullUrl":"http://x/Composition/1","resource":{"resourceType":"Composition","status":"final","type":{"text":"x"},"date":"2026","author":[{"display":"x"}],"title":"x"}}]`,
	} {
		path := "/aa/fhir/" + typ
		r := w.want(w.do("POST", path, `{"resourceType":"`+typ+`",`+fields+`}`), 201).json(t)
		id := r["id"].(string)
		w.want(w.do("GET", path+"/"+id, ""), 200)
		if ids, _ := w.searchAll(path + "?_id=" + id); len(ids) != 1 {
			t.Errorf("%s: search found %v", typ, ids)
		}
		w.want(w.do("GET", "/bb/fhir/"+typ+"/"+id, ""), 404)
		w.want(w.do("DELETE", path+"/"+id, ""), 204)
	}
	w.want(w.do("POST", "/aa/fhir/Encounter", `{"resourceType":"Encounter","status":"finished"}`), 422)
	w.want(w.do("POST", "/aa/fhir/Encounter", `{"resourceType":"Encounter","status":"finished","class":{"code":"AMB"},"subject":{"reference":"Patient/nobody"}}`), 422)
}
