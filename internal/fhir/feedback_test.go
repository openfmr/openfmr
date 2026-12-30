package fhir

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestValueSetFilters(t *testing.T) {
	system, err := ReadCodeSystem([]byte(`{"resourceType":"CodeSystem","url":"http://x/places","content":"complete",
		"property":[{"code":"level","type":"code"},{"code":"capital","type":"boolean"},{"code":"unused","type":"string"}],
		"concept":[
			{"code":"3","display":"North","property":[{"code":"level","valueCode":"province"},{"code":"capital","valueBoolean":true}],
				"concept":[{"code":"306","display":"Hill","property":[{"code":"level","valueCode":"district"}],
					"concept":[{"code":"30608","property":[{"code":"level","valueCode":"local"},{"code":"kind","valueCoding":{"code":"rural"}}]}]}]},
			{"code":"4","property":[{"code":"level","valueString":"province"}]},
			{"code":"9"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ property, op, value, yes, unknown string }{
		{"level", "=", "province", "3 4", ""},
		{"level", "in", "district, local", "306 30608", ""},
		{"level", "not-in", "district,local", "3 4 9", ""},
		{"level", "exists", "true", "3 306 30608 4", ""},
		{"level", "exists", "false", "9", ""},
		{"level", "regex", "pro.*", "3 4", ""},
		{"level", "regex", "pro", "", ""},
		{"level", "regex", "(", "", "3 306 30608 4 9"},
		{"level", "is-a", "province", "", "3 306 30608 4 9"},
		{"level", "newer", "x", "", "3 306 30608 4 9"},
		{"kind", "=", "rural", "30608", ""},
		{"capital", "=", "true", "3", ""},
		{"capital", "=", "false", "", "306 30608 4 9"}, // nothing is written, which can mean false
		{"unused", "=", "x", "", ""},
		{"nowhere", "=", "x", "", "3 306 30608 4 9"}, // a mistake in the value set decides nothing
		{"display", "regex", "N.*|H.*", "3 306", ""},
		{"parent", "=", "3", "306", ""},
		{"concept", "is-a", "306", "306 30608", ""},
		{"concept", "descendent-of", "3", "306 30608", ""},
		{"concept", "is-not-a", "3", "4 9", ""},
		{"concept", "generalizes", "306", "3 306", ""},
		{"code", "in", "4,9", "4 9", ""},
	} {
		var is, unsure []string
		for _, code := range []string{"3", "306", "30608", "4", "9"} {
			switch system.lets(code, codeFilter{tt.property, tt.op, tt.value}) {
			case yes:
				is = append(is, code)
			case unknown:
				unsure = append(unsure, code)
			}
		}
		if got, open := strings.Join(is, " "), strings.Join(unsure, " "); got != tt.yes || open != tt.unknown {
			t.Errorf("%s %s %s = %q, unknown %q; want %q, unknown %q", tt.property, tt.op, tt.value, got, open, tt.yes, tt.unknown)
		}
	}
}

func TestReferenceFormat(t *testing.T) {
	for s, want := range map[string]bool{
		"Patient/123": true, "Patient/123/_history/2": true, "https://example.org/fhir/Patient/1": true, "http://example.org/other?x=1": true,
		"urn:uuid:8c42de09-10d9-4dff-8042-708a3899ae10": true, "urn:oid:1.2.3": true, "Patient?identifier=http://x|1": true, "#": true, "#a": true,
		"urn:uuid:8C42DE09-10D9-4DFF-8042-708A3899AE10": true, "urn:uuid:not-a-uuid": false, "URN:UUID:x": false, "urn:uuid:": false, "urn:oid:1.02": false, "urn:oid:x": false, "urn:isbn:1": true,
		"patient 123": false, "123": false, "Patient": false, "Patient/": false, "patient/123": false, "Nothing/1": false, "Patient/a b": false,
		"Patient/1/2": false, "/Patient/1": false, "Patient?": false, "Patient/1/_history/": false, "http://example.org/a b": false, "#a b": false, "Patient/" + strings.Repeat("1", 65): false,
	} {
		if got := isReference(s); got != want {
			t.Errorf("%q is a reference: %v", s, got)
		}
	}
	o, _ := Parse([]byte(`{"resourceType":"Encounter","status":"finished","class":{"code":"AMB"},"subject":{"reference":"patient 123"}}`))
	issues := Validate("Encounter", o)
	if len(issues) != 1 || issues[0].Code != WrongReference || issues[0].Path != "Encounter.subject.reference" || strings.Contains(issues[0].Message, "123") {
		t.Errorf("issues = %+v", issues)
	}
}

func TestSound(t *testing.T) {
	for _, tt := range []struct{ name, body, left string }{ // left is empty if the profiles can't be checked
		{"nothing wrong", `{"resourceType":"Patient","active":true}`, `{"active":true,"resourceType":"Patient"}`},
		{"unknown element", `{"resourceType":"Patient","active":true,"birthdate":"x"}`, `{"active":true,"resourceType":"Patient"}`},
		{"wrong date", `{"resourceType":"Patient","active":true,"birthDate":"01/02/2000"}`, `{"active":true,"resourceType":"Patient"}`},
		{"list for a value", `{"resourceType":"Patient","active":[true],"gender":"male"}`, `{"gender":"male","resourceType":"Patient"}`},
		{"in a list", `{"resourceType":"Patient","name":[{"family":"A"},{"family":3,"text":"b"}]}`, `{"name":[{"family":"A"},{"text":"b"}],"resourceType":"Patient"}`},
		{"a whole item", `{"resourceType":"Patient","name":["A",{"text":"b"}]}`, `{"name":[null,{"text":"b"}],"resourceType":"Patient"}`},
		{"a value in a list", `{"resourceType":"Patient","name":[{"given":["A",3]}]}`, `{"name":[{"given":["A",null]}],"resourceType":"Patient"}`},
		{"all that was in it", `{"resourceType":"Patient","name":[{"x":1}]}`, `{"name":[{}],"resourceType":"Patient"}`},
		{"only a wrong code", `{"resourceType":"Patient","gender":"M"}`, `{"gender":"M","resourceType":"Patient"}`},
		{"inside a Bundle", `{"resourceType":"Bundle","type":"collection","entry":[{"fullUrl":"http://a","resource":{"resourceType":"Patient","x":1,"active":true}}]}`,
			`{"entry":[{"fullUrl":"http://a","resource":{"active":true,"resourceType":"Patient"}}],"resourceType":"Bundle","type":"collection"}`},
		{"no resource in a Bundle", `{"resourceType":"Bundle","type":"collection","entry":[{"fullUrl":"http://a","resource":{"resourceType":"X"}}]}`,
			`{"entry":[{"fullUrl":"http://a"}],"resourceType":"Bundle","type":"collection"}`},
		{"too much is wrong", `{"resourceType":"Patient"` + many(25) + `}`, ""},
	} {
		o, err := Parse([]byte(tt.body))
		if err != nil {
			t.Fatal(tt.name, err)
		}
		before, _ := Marshal(o)
		sound, ok := Sound(o, Validate(o["resourceType"].(string), o))
		got := ""
		if ok {
			b, _ := Marshal(sound)
			got = string(b)
		}
		if got != tt.left {
			t.Errorf("%s: left %s, want %s", tt.name, got, tt.left)
		}
		if after, _ := Marshal(o); string(after) != string(before) {
			t.Errorf("%s: the resource itself was changed", tt.name)
		}
	}
}

func many(n int) (s string) {
	for i := range n {
		s += fmt.Sprintf(`,"x%d":1`, i)
	}
	return s
}

func TestUnrelated(t *testing.T) {
	issues := []Issue{{Code: WrongValue, Path: "Patient.name[1].family"}, {Code: NotInValueSet, Path: "Patient.gender"}, {Code: Rule, Path: "Patient.contact[0]"}}
	var found []Finding
	for _, f := range []Issue{
		{Code: Required, Path: "Patient.name[1].family"}, {Code: Rule, Path: "Patient.name[1]"}, {Code: Required, Path: "Patient.name"}, {Code: Rule, Path: "Patient"}, {Code: NotInValueSet, Path: "Patient.gender"},
		{Code: Required, Path: "Patient.name[0].family"}, {Code: Required, Path: "Patient.nameless"}, {Code: Rule, Path: "Patient.contact[0]"}, {Code: Required, Path: "Patient.birthDate"},
	} {
		found = append(found, Finding{Broken, f})
	}
	var left []string
	for _, f := range Unrelated(found, issues) {
		left = append(left, f.Path)
	}
	if want := []string{"Patient.name[0].family", "Patient.nameless", "Patient.contact[0]", "Patient.birthDate"}; !slices.Equal(left, want) {
		t.Errorf("left %q, want %q", left, want)
	}
}

func TestPositions(t *testing.T) {
	body := "{\n  \"resourceType\": \"Patient\",\n  \"name\": [\n    {\"text\": \"नेपाल\", \"family\": 3},\n    { \"given\" : [ \"a\", 5 ] }\n  ]\n}"
	want := map[string]Position{
		"Patient":                      {1, 1},
		"Patient.birthDate":            {1, 1}, // missing, so where it should be in
		"Patient.name":                 {3, 11},
		"Patient.name[0].family":       {4, 33},
		"Patient.name[1]":              {5, 5},
		"Patient.name[1].given[1]":     {5, 24},
		"Patient.name[1].family.x[3].": {5, 5},
	}
	var paths []string
	for p := range want {
		paths = append(paths, p)
	}
	for p, at := range Positions([]byte(body), false, "Patient", paths) {
		if at != want[p] {
			t.Errorf("%s is at %v, want %v", p, at, want[p])
		}
	}
	inside := `{"resourceType":"Parameters","parameter":[{"name":"x"},` + "\n" + `{"name":"resource","resource":{"resourceType":"Patient","active":1}}]}`
	if got := Positions([]byte(inside), false, "Parameters.parameter[1].resource", []string{"Patient.active"})["Patient.active"]; got != (Position{2, 66}) {
		t.Errorf("inside Parameters it is at %v", got)
	}
}
