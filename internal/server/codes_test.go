package server_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/openfmr/openfmr/internal/codelist"
	"github.com/openfmr/openfmr/internal/packages"
	"github.com/openfmr/openfmr/internal/store"
)

// A large code system that an organisation loaded itself is checked without a terminology server.
func TestLoadedCodes(t *testing.T) {
	w := start(t)
	const sct = "http://snomed.info/sct"
	const profile = "http://example.org/fhir/StructureDefinition/finding"
	binding := func(path, set string) string {
		return `{"path":"Condition.` + path + `","min":0,"max":"*","binding":{"strength":"required","valueSet":"http://example.org/` + set + `"}}`
	}
	set := func(name, op, value string) string {
		return `{"resourceType":"ValueSet","url":"http://example.org/` + name + `","compose":{"include":[{"system":"` + sct + `","filter":[{"property":"concept","op":"` + op + `","value":"` + value + `"}]}]}}`
	}
	w.addPackage("aa", "example.codes",
		`{"resourceType":"StructureDefinition","url":"`+profile+`","type":"Condition","snapshot":{"element":[{"path":"Condition"},`+
			binding("bodySite", "sites")+`,`+binding("severity", "below")+`,`+binding("category", "others")+`]}}`,
		set("sites", "is-a", "100"), set("below", "descendent-of", "100"), set("others", "is-not-a", "100"))

	// 100 is wider than 110, which is wider than 111, which is also under 200. 300 and 301 are a circle.
	list := store.CodeList{ID: packages.ID{Name: "sct", Version: "1"}, URL: sct, SystemVersion: "v1", Codes: []codelist.Entry{
		{Code: "100"}, {Code: "200"}, {Code: "110", Parents: []string{"100"}}, {Code: "111", Display: "x", Parents: []string{"200", "110"}},
		{Code: "300", Parents: []string{"301"}}, {Code: "301", Parents: []string{"300"}},
	}}
	add := func(want bool) {
		t.Helper()
		if added, err := store.AddCodes(t.Context(), w.admin, list); err != nil || added != want {
			t.Fatalf("added %t: %v", added, err)
		}
	}
	validate := func(tenant, more, want string) {
		t.Helper()
		r := w.want(w.do("POST", "/"+tenant+"/fhir/Condition/$validate", `{"resourceType":"Condition","subject":{"reference":"Patient/p1"}`+more+`}`), 200)
		var got []string
		for _, i := range r.json(t)["issue"].([]any) {
			if i := i.(map[string]any); i["severity"] != "information" {
				got = append(got, fmt.Sprint(i["severity"], " ", i["expression"]))
			}
		}
		if s := strings.Join(got, "; "); s != want {
			t.Errorf("%s %s: %q, want %q", tenant, more, s, want)
		}
	}
	code := func(name, code string) string {
		return `,"` + name + `":{"coding":[{"system":"` + sct + `","code":"` + code + `"}]}`
	}
	many := func(name, c string) string {
		return `,"` + name + `":[{"coding":[{"system":"` + sct + `","code":"` + c + `"}]}]`
	}
	named := `,"meta":{"profile":["` + profile + `"]}`

	add(true)
	add(false)
	validate("aa", code("code", "999"), "") // nobody uses it yet
	if err := store.UsePackage(t.Context(), w.admin, "aa", list.ID); err != nil {
		t.Fatal(err)
	}
	validate("aa", code("code", "111"), "")
	validate("aa", code("code", "999"), "error [Condition.code.coding[0]]")
	validate("bb", code("code", "999"), "") // another tenant must not see that it is there
	validate("aa", code("code", "111:200=100"), "warning [Condition.code.coding[0]]")
	validate("aa", `,"code":{"coding":[{"system":"`+sct+`","version":"v2","code":"999"}]}`, "")
	for c, want := range map[string]string{"100": "", "110": "", "111": "", "200": "error [Condition.bodySite[0]]", "300": "error [Condition.bodySite[0]]"} {
		validate("aa", named+many("bodySite", c), want)
	}
	validate("aa", named+code("severity", "100"), "error [Condition.severity]")
	validate("aa", named+code("severity", "111"), "")
	validate("aa", named+many("category", "111"), "error [Condition.category[0]]")
	validate("aa", named+many("category", "200"), "")

	// The server refuses such records when it is told to, also without a terminology server.
	if err := store.RefuseProfileErrors(t.Context(), w.admin, "aa", true); err != nil {
		t.Fatal(err)
	}
	w.want(w.do("PUT", "/aa/fhir/Patient/p1", `{"resourceType":"Patient","id":"p1"}`), 201)
	w.want(w.do("PUT", "/aa/fhir/Condition/c1", `{"resourceType":"Condition","id":"c1","subject":{"reference":"Patient/p1"}`+named+code("code", "999")+`}`), 422)
	w.want(w.do("PUT", "/aa/fhir/Condition/c1", `{"resourceType":"Condition","id":"c1","subject":{"reference":"Patient/p1"}`+named+code("code", "110")+`}`), 201)

	// One record can't ask without end.
	var codings []string
	for i := range 2500 {
		codings = append(codings, fmt.Sprintf(`{"system":"%s","code":"%d"}`, sct, 5000+i))
	}
	r := w.want(w.do("POST", "/aa/fhir/Condition/$validate", `{"resourceType":"Condition","subject":{"reference":"Patient/p1"},"code":{"coding":[`+strings.Join(codings, ",")+`]}}`), 200)
	if !strings.Contains(string(r.body), "does not exist") {
		t.Errorf("many codes: %.300s", r.body)
	}

	list.Codes = list.Codes[:2]
	if _, err := store.AddCodes(t.Context(), w.admin, list); err == nil || !strings.Contains(err.Error(), "with other codes") {
		t.Errorf("the codes of a version were changed: %v", err)
	}
}
