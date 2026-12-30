package server_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/openfmr/openfmr/internal/store"
	"github.com/openfmr/openfmr/internal/terminology"
)

func TestTerminology(t *testing.T) {
	w := start(t)
	const profile = "http://example.org/fhir/StructureDefinition/finding"
	w.addPackage("aa", "example.codes",
		`{"resourceType":"StructureDefinition","url":"`+profile+`","type":"Condition","snapshot":{"element":[{"path":"Condition"},
			{"path":"Condition.bodySite","min":0,"max":"*","binding":{"strength":"required","valueSet":"http://example.org/sites"}},
			{"path":"Condition.severity","min":0,"max":"1","binding":{"strength":"required","valueSet":"http://example.org/remote"}}]}}`,
		`{"resourceType":"ValueSet","url":"http://example.org/sites","compose":{"include":[{"system":"http://snomed.info/sct","filter":[{"property":"concept","op":"is-a","value":"100"}]}]}}`)

	// Codes 1 to 199 exist, and 101 to 199 are under 100.
	var mu sync.Mutex
	var asked []string
	broken, busiest := false, 0
	terms := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, r.URL.String())
		if broken {
			res.WriteHeader(503)
			return
		}
		busiest = max(busiest, w.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND usename = 'openfmr_app' AND state LIKE 'idle in transaction%'`))
		n := 0
		_, _ = fmt.Sscan(r.FormValue("code"), &n)
		parameter := `{"resourceType":"Parameters","parameter":[{"name":"result","valueBoolean":%t}]}`
		switch r.URL.Path {
		case "/CodeSystem/$validate-code":
			fmt.Fprintf(res, parameter, n > 0 && n < 200)
		case "/ValueSet/$validate-code":
			if r.FormValue("url") != "http://example.org/remote" {
				res.WriteHeader(404)
				return
			}
			fmt.Fprintf(res, parameter, n == 7)
		case "/ValueSet/$expand":
			fmt.Fprint(res, `{"resourceType":"ValueSet","expansion":{"contains":[{"system":"http://snomed.info/sct","code":"7"}]}}`)
		case "/CodeSystem/$subsumes":
			_, _ = fmt.Sscan(r.FormValue("codeB"), &n)
			fmt.Fprintf(res, `{"resourceType":"Parameters","parameter":[{"name":"outcome","valueCode":"%s"}]}`, map[bool]string{true: "subsumes", false: "not-subsumed"}[n > 100 && n < 200])
		default:
			fmt.Fprintf(res, `{"resourceType":"Bundle","entry":[{"resource":{"url":%q,"content":"complete"}}]}`, r.FormValue("url"))
		}
	}))
	defer terms.Close()
	connect := func() {
		t.Helper()
		c, err := terminology.New(terms.URL, "", slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		w.server.Terminology = c
	}

	w.want(w.do("PUT", "/aa/fhir/Patient/p1", `{"resourceType":"Patient","id":"p1"}`), 201)
	condition := func(id, more string) string {
		return `{"resourceType":"Condition","id":"` + id + `","subject":{"reference":"Patient/p1"}` + more + `}`
	}
	sct := func(name, code string) string {
		return `,"` + name + `":{"coding":[{"system":"http://snomed.info/sct","code":"` + code + `"}]}`
	}
	named := `,"meta":{"profile":["` + profile + `"]}`
	site := func(code string) string {
		return `,"bodySite":[{"coding":[{"system":"http://snomed.info/sct","code":"` + code + `"}]}]`
	}
	validate := func(body, want string) {
		t.Helper()
		r := w.want(w.do("POST", "/aa/fhir/Condition/$validate", body), 200)
		var got []string
		for _, i := range r.json(t)["issue"].([]any) {
			if i := i.(map[string]any); i["severity"] != "information" {
				got = append(got, fmt.Sprint(i["severity"], " ", i["code"], " ", i["expression"]))
			}
		}
		if strings.Join(got, "\n") != want {
			t.Errorf("%s: %q, want %q: %s", body, got, want, r.body)
		}
	}
	validate(condition("x", sct("code", "999")), "") // nobody to ask yet
	connect()
	validate(condition("x", sct("code", "5")), "")
	validate(condition("x", sct("code", "999")), "error invalid [Condition.code.coding[0]]")
	validate(condition("x", sct("code", "5:6=7")), "warning not-supported [Condition.code.coding[0]]")
	validate(condition("x", named+site("150")), "")
	validate(condition("x", named+site("50")), "error invalid [Condition.bodySite[0]]")
	validate(condition("x", named+sct("severity", "7")), "")
	validate(condition("x", named+sct("severity", "8")), "error invalid [Condition.severity]")

	// Saving asks only if a wrong code would be a reason to refuse the record.
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(asked) }
	before := count()
	w.want(w.do("PUT", "/aa/fhir/Condition/c1", condition("c1", named+sct("code", "901"))), 201)
	if err := store.RefuseProfileErrors(t.Context(), w.admin, "aa", true); err != nil {
		t.Fatal(err)
	}
	w.want(w.do("PUT", "/aa/fhir/Condition/c2", condition("c2", sct("code", "902"))), 201) // names no profile
	if n := count(); n != before {
		t.Errorf("asked %d times without a reason", n-before)
	}
	records := w.count(`SELECT count(*) FROM resource`)
	if r := w.want(w.do("PUT", "/aa/fhir/Condition/c3", condition("c3", named+sct("code", "903"))), 422); !strings.Contains(string(r.body), "Condition.code") {
		t.Errorf("it does not say what is wrong: %s", r.body)
	}
	if r := w.bundle("transaction", entry("", "PUT", "Condition/c4", condition("c4", named+sct("code", "4"))), entry("", "PUT", "Condition/c5", condition("c5", named+sct("code", "904")))); r.StatusCode != 422 || !strings.Contains(string(r.body), "Bundle.entry[1]") {
		t.Errorf("transaction: status %d: %s", r.StatusCode, r.body)
	}
	if n := w.count(`SELECT count(*) FROM resource`); n != records {
		t.Errorf("%d refused records were saved", n-records)
	}
	w.want(w.bundle("transaction", entry("", "PUT", "Condition/c4", condition("c4", named+sct("code", "4"))), entry("", "PUT", "Condition/c5", condition("c5", named+site("151")))), 200)
	if got := w.importLines("aa", condition("i1", named+sct("code", "6")), condition("i2", named+sct("code", "906"))); got["created"] != "1" || got["failed"] != "1" {
		t.Errorf("import: %v", got)
	}
	if busiest > 0 {
		t.Errorf("%d transactions were open while the terminology server was asked", busiest)
	}

	// Its problems are no reason to refuse a record.
	mu.Lock()
	broken = true
	for _, a := range asked {
		if strings.Contains(a, "p1") || strings.Contains(a, "aa") {
			t.Errorf("it was told about the patient or the tenant: %s", a)
		}
	}
	mu.Unlock()
	connect()
	validate(condition("x", sct("code", "999")), "warning not-supported [Condition.code.coding[0]]")
	w.want(w.do("PUT", "/aa/fhir/Condition/c6", condition("c6", named+sct("code", "905"))), 201)
}
