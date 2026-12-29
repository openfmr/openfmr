package fhir

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	o, err := Parse([]byte(`{"b":1.50,"a":[0.010,null,{"c":"<é>"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Marshal(o)
	if want := `{"a":[0.010,null,{"c":"<é>"}],"b":1.50}`; err != nil || string(b) != want {
		t.Errorf("got %s (%v), want %s", b, err, want)
	}
	for name, body := range map[string]string{
		"empty":              ``,
		"not an object":      `[1]`,
		"cut short":          `{"a":`,
		"unclosed list":      `{"a":[1`,
		"trailing content":   `{} {}`,
		"repeated name":      `{"a":1,"a":2}`,
		"nested repeat":      `{"x":[{"a":1,"a":2}]}`,
		"bad UTF-8":          "{\"a\":\"\xff\"}",
		"NUL":                `{"a":"\u0000"}`,
		"NUL in a name":      `{"\u0000":1}`,
		"huge exponent":      `{"a":1e99999}`,
		"tiny exponent":      `{"a":1E-99999}`,
		"overflow exponent":  `{"a":1e99999999999999999999}`,
		"very long number":   `{"a":1` + strings.Repeat("0", 100) + `}`,
		"nested too deeply":  `{"a":` + strings.Repeat("[", 100) + strings.Repeat("]", 100) + `}`,
		"leading zero":       `{"a":01}`,
		"text without quote": `{"a":Smith}`,
	} {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "Smith") {
			t.Errorf("%s: the error repeats the content", name)
		}
	}
}

func TestValidate(t *testing.T) {
	const ns = `xmlns=\"http://www.w3.org/1999/xhtml\"`
	tests := []struct{ name, fields, wantPath string }{
		{"minimal", ``, ""},
		{"common fields", `,"id":"a","active":true,"name":[{"use":"official","family":"Sharma","given":["Sita","Devi"]}],
			"gender":"female","birthDate":"1990-02","multipleBirthInteger":2,"telecom":[{"system":"phone","value":"1","rank":1}]`, ""},
		{"extension on a simple value", `,"_birthDate":{"extension":[{"url":"http://x","valueDateTime":"1990-01-01T10:00:00Z"}]}`, ""},
		{"null given name with extension", `,"name":[{"given":["A",null],"_given":[null,{"extension":[{"url":"http://x","valueCode":"y"}]}]}]`, ""},
		{"narrative", `,"text":{"status":"generated","div":"<div ` + ns + `><p class=\"x\">Hi&nbsp;<b>there</b><br/></p></div>"}`, ""},
		{"contained", `,"contained":[{"resourceType":"Organization","id":"o","name":"x"}],"managingOrganization":{"reference":"#o"}`, ""},

		{"unknown element", `,"nmae":[]`, "Patient.nmae"},
		{"unknown nested element", `,"name":[{"last":"x"}]`, "Patient.name[0].last"},
		{"wrong type", `,"active":"true"`, "Patient.active"},
		{"list expected", `,"name":{"family":"x"}`, "Patient.name"},
		{"empty list", `,"name":[]`, "Patient.name"},
		{"empty object", `,"name":[{}]`, "Patient.name[0]"},
		{"empty text", `,"name":[{"family":""}]`, "Patient.name[0].family"},
		{"null", `,"gender":null`, "Patient.gender"},
		{"null without extension", `,"name":[{"given":[null]}]`, "Patient.name[0].given[0]"},
		{"unknown code", `,"gender":"F"`, "Patient.gender"},
		{"impossible date", `,"birthDate":"2023-02-30"`, "Patient.birthDate"},
		{"date with time", `,"birthDate":"2023-02-01T00:00:00Z"`, "Patient.birthDate"},
		{"time without zone", `,"deceasedDateTime":"2023-02-01T00:00:00"`, "Patient.deceasedDateTime"},
		{"fraction", `,"multipleBirthInteger":1.5`, "Patient.multipleBirthInteger"},
		{"two choices", `,"deceasedBoolean":true,"deceasedDateTime":"2023"`, "Patient.deceased[x]"},
		{"missing required", `,"link":[{"type":"refer"}]`, "Patient.link[0].other"},
		{"extension without content", `,"extension":[{"url":"http://x"}]`, "Patient.extension[0]"},
		{"extension without url", `,"extension":[{"valueCode":"x"}]`, "Patient.extension[0].url"},
		{"bad base64", `,"photo":[{"data":"***"}]`, "Patient.photo[0].data"},
		{"script in narrative", `,"text":{"status":"generated","div":"<div ` + ns + `><script>x</script></div>"}`, "Patient.text.div"},
		{"event in narrative", `,"text":{"status":"generated","div":"<div ` + ns + ` onclick=\"x\">x</div>"}`, "Patient.text.div"},
		{"script link in narrative", `,"text":{"status":"generated","div":"<div ` + ns + `><a href=\" javascript:x\">x</a></div>"}`, "Patient.text.div"},
		{"script in contained narrative", `,"contained":[{"resourceType":"Organization","id":"o","name":"x","text":{"status":"generated","div":"<div ` + ns + `><script>x</script></div>"}}],"managingOrganization":{"reference":"#o"}`, "Patient.contained[0].text.div"},
		{"safe style and links", `,"text":{"status":"generated","div":"<div ` + ns + `><p style=\"color: red; background: url(data:image/png;base64,AA==)\"><a href=\"page.html#x\">x</a></p></div>"}`, ""},
		{"style that loads", `,"text":{"status":"generated","div":"<div ` + ns + `><p style=\"background: URL(https://x)\">x</p></div>"}`, "Patient.text.div"},
		{"style that covers", `,"text":{"status":"generated","div":"<div ` + ns + `><p style=\"position: fixed\">x</p></div>"}`, "Patient.text.div"},
		{"hidden script link", `,"text":{"status":"generated","div":"<div ` + ns + `><a href=\"java&#10;script:x\">x</a></div>"}`, "Patient.text.div"},
		{"two divs", `,"text":{"status":"generated","div":"<div ` + ns + `>x</div><div ` + ns + `>x</div>"}`, "Patient.text.div"},
		{"nobody refers to contained", `,"contained":[{"resourceType":"Organization","id":"o","name":"x"}]`, "Patient.contained[0]"},
		{"contained refers to outer", `,"contained":[{"resourceType":"Basic","id":"b","code":{"text":"x"},"subject":{"reference":"#"}}]`, ""},
		{"missing contained", `,"managingOrganization":{"reference":"#o"}`, "Patient.managingOrganization"},
		{"invalid contained", `,"contained":[{"resourceType":"Organization","id":"o","name":"x","nmae":"y"}],"managingOrganization":{"reference":"#o"}`, "Patient.contained[0].nmae"},
		{"unknown contained type", `,"contained":[{"resourceType":"Person1","id":"o"}],"managingOrganization":{"reference":"#o"}`, "Patient.contained[0].resourceType"},
		{"wrong target", `,"managingOrganization":{"reference":"Patient/1"}`, "Patient.managingOrganization"},
		{"wrong target elsewhere", `,"managingOrganization":{"reference":"https://x.example/fhir/Patient/1"}`, "Patient.managingOrganization"},
		{"unknown target", `,"managingOrganization":{"reference":"urn:uuid:0b1f7a0e-0000-4000-8000-000000000000"}`, ""},
		{"rule: contact", `,"contact":[{"gender":"male"}]`, "Patient.contact[0]"},
		{"rule: period", `,"name":[{"text":"x","period":{"start":"2026-02","end":"2026-01-31"}}]`, "Patient.name[0].period"},
		{"rule that can't be decided", `,"name":[{"text":"x","period":{"start":"2026-01","end":"2026-01-31"}}]`, ""},
		{"SVG", `,"text":{"status":"generated","div":"<div ` + ns + `><b xmlns=\"http://www.w3.org/2000/svg\">x</b></div>"}`, "Patient.text.div"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o, err := Parse([]byte(`{"resourceType":"Patient"` + tt.fields + `}`))
			if err != nil {
				t.Fatal(err)
			}
			issues := Validate("Patient", o)
			if tt.wantPath == "" {
				if len(issues) > 0 {
					t.Errorf("issues = %v", issues)
				}
				return
			}
			if len(issues) != 1 || issues[0].Path != tt.wantPath {
				t.Errorf("issues = %v, want one at %s", issues, tt.wantPath)
			}
		})
	}
}

// Every type named in the definitions must be defined, or its content would go unchecked.
func TestDefinitionsAreComplete(t *testing.T) {
	if len(Types) != 144 {
		t.Errorf("%d resource types, want 144", len(Types))
	}
	for _, d := range definitions {
		for name, e := range d.elements {
			if primitives[e.typ] == nil && definitions[e.typ] == nil {
				t.Errorf("%s.%s has unknown type %s", d.name, name, e.typ)
			}
			for _, target := range e.targets {
				if !IsResource(target) {
					t.Errorf("%s.%s refers to unknown type %s", d.name, name, target)
				}
			}
		}
	}
}

// One example of each kind of check, outside Patient.
func TestValidateOtherTypes(t *testing.T) {
	const condition = `{"resourceType":"Condition","subject":{"reference":"Patient/1"},"clinicalStatus":{"coding":[{"system":"http://terminology.hl7.org/CodeSystem/condition-clinical","code":"`
	for body, wantPath := range map[string]string{
		condition + `active"}]}}`:                            "",
		condition + `sick"}]}}`:                              "Condition.clinicalStatus",
		condition + `active"}]},"abatementDateTime":"2026"}`: "Condition", // con-4
		`{"resourceType":"Condition"}`:                       "Condition.subject",
		`{"resourceType":"MedicationRequest","status":"active","intent":"order","subject":{"reference":"Patient/1"}}`:                                                      "MedicationRequest.medication[x]",
		`{"resourceType":"Bundle","type":"collection","total":1}`:                                                                                                          "Bundle", // bdl-1
		`{"resourceType":"Bundle","type":"collection","entry":[{"fullUrl":"http://x/Patient/1","resource":{"resourceType":"Patient","gender":"x"}}]}`:                      "Bundle.entry[0].resource.gender",
		`{"resourceType":"Bundle","type":"collection","entry":[{"fullUrl":"http://x/1","resource":{"resourceType":"Patient","managingOrganization":{"reference":"#o"}}}]}`: "Bundle.entry[0].resource.managingOrganization",
		`{"resourceType":"Observation","status":"final","code":{"text":"x"},"referenceRange":[{"low":{"value":1,"comparator":"<"}}]}`:                                      "Observation.referenceRange[0].low", // sqty-1
		`{"resourceType":"Questionnaire","status":"draft","item":[{"linkId":"a","type":"group"}]}`:                                                                         "Questionnaire.item[0]",             // que-1
		`{"resourceType":"Nothing"}`: "resourceType",
	} {
		o, err := Parse([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		issues := Validate(o["resourceType"].(string), o)
		if wantPath == "" && len(issues) > 0 || wantPath != "" && (len(issues) != 1 || issues[0].Path != wantPath) {
			t.Errorf("%s\nissues = %v, want %q", body, issues, wantPath)
		}
	}
}

func TestExpressions(t *testing.T) {
	o, err := Parse([]byte(`{"resourceType":"Patient","active":true,"birthDate":"1990-05","multipleBirthInteger":2,
		"name":[{"use":"official","family":"A","given":["B","C"]},{"use":"old","family":"D","_given":[{"id":"x"}]}],
		"telecom":[{"rank":1},{"rank":3}],"generalPractitioner":[{"reference":"Organization/1"},{"reference":"http://x/Practitioner/2"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for source, want := range map[string]string{
		"Patient.name.given.where(hasValue())":       "B C",
		"name.where(use = 'old').family":             "D",
		"Observation.name":                           "",
		"name[1].family | name.family":               "D A",
		"multipleBirth":                              "2",
		"multipleBirth is integer":                   "true",
		"multipleBirth is Boolean":                   "false",
		"(Patient.multipleBirth as integer) + 1 = 3": "true",
		"name.given.count()":                         "3",
		"name[1].given.hasValue()":                   "false",
		"telecom.all(rank > 0) and active":           "true",
		"telecom.exists(rank > 2)":                   "true",
		"birthDate < birthDate":                      "false",
		"death > 1 or active":                        "true",
		"nothing and active":                         "",
		"nothing implies active":                     "true",
		"active implies active.not()":                "false",
		"active xor active":                          "false",
		"generalPractitioner.where(resolve() is Practitioner).reference": "http://x/Practitioner/2",
		"'a' & 'b' in ('ab' | 'c')":                                      "true",
		"name.family.isDistinct()":                                       "true",
		"'abc'.substring(1)":                                             "bc",
		"'abc'.substring(1, 1)":                                          "b",
		"'abc'.matches('b')":                                             "false",
		"iif(active, 'y', 'n')":                                          "y",
		"name.family.combine(name.family).tail().first()":                "D",
		"name.family.intersect('D')":                                     "D",
		"{}.empty()":                                                     "true",
	} {
		x, err := Compile(source)
		if err != nil {
			t.Error(err)
			continue
		}
		found, err := x.Find("Patient", o)
		if err != nil {
			t.Error(err)
		}
		var got []string
		for _, it := range found {
			got = append(got, fmt.Sprint(it.Value))
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s = %v, want %s", source, got, want)
		}
	}
	for _, source := range []string{"", "a.", "a b", "(a", "a = ", "'x", "nope()", "a.where()", "a ~ b", "1 ~ 2", "a is cat", "$other", "a[b]"} {
		if _, err := Compile(source); err == nil {
			t.Errorf("%q was accepted", source)
		}
	}
}

// A resource made to be slow must not take much longer than its size explains. This compares two
// sizes, because the time alone depends on the machine and on the race detector.
func TestSlowResource(t *testing.T) {
	wide := func(n int) string {
		var items []string
		for i := range n {
			items = append(items, fmt.Sprintf(`{"linkId":"%d","type":"display"}`, i))
		}
		return `{"resourceType":"Questionnaire","status":"draft","item":[` + strings.Join(items, ",") + `]}`
	}
	nested := func(n int) string {
		return `{"resourceType":"Bundle","type":"collection","entry":[` + strings.Repeat(`{"link":[{"relation":"a","url":"a"}]},`, n) + `{"fullUrl":"http://x"}]}`
	}
	for name, tt := range map[string]struct {
		body func(n int) string
		n    int
	}{"wide": {wide, 60_000}, "nested": {nested, 40_000}} {
		measure := func(n int) time.Duration {
			o, err := Parse([]byte(tt.body(n)))
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			Validate(o["resourceType"].(string), o)
			return time.Since(start)
		}
		// Four times the size should take 4 times as long. If each part looked at all others, it
		// would be 16 times. Other work on the machine can disturb one try, but hardly all of them.
		var small, large time.Duration
		for try := range 4 {
			if d := measure(tt.n / 4); try == 0 || d < small {
				small = d
			}
			if d := measure(tt.n); try == 0 || d < large {
				large = d
			}
			if large < 8*small {
				break
			}
		}
		t.Logf("%s: %v, and %v for a quarter", name, large, small)
		if large >= 8*small || large > time.Minute {
			t.Errorf("%s: %v, but only %v for a quarter of the size", name, large, small)
		}
	}
}

func BenchmarkValidateObservation(b *testing.B) {
	o, err := Parse([]byte(`{"resourceType":"Observation","status":"final","code":{"coding":[{"system":"http://loinc.org","code":"1"}]},
		"subject":{"reference":"Patient/1"},"effectiveDateTime":"2026-01-01","valueQuantity":{"value":5.4,"unit":"mg","system":"http://unitsofmeasure.org","code":"mg"}}`))
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if issues := Validate("Observation", o); len(issues) > 0 {
			b.Fatal(issues)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(`{"resourceType":"Patient","name":[{"given":[null]}],"x":1.0e2}`))
	f.Add([]byte(`{"resourceType":"Bundle","type":"collection","entry":[{"fullUrl":"a","resource":{"resourceType":"Observation","status":"final","code":{"coding":[{"code":"x"}]},"contained":[{"resourceType":"Device","id":"d"}],"device":{"reference":"#d"},"valueQuantity":{"value":1},"effectivePeriod":{"start":"2026"}}}]}`))
	f.Add([]byte(`{"resourceType":"Questionnaire","status":"draft","item":[{"linkId":"a","type":"group","item":[{"linkId":"b","type":"choice","enableWhen":[{"question":"a","operator":"exists","answerBoolean":true}]}]}]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		o, err := Parse(b)
		if err != nil {
			return
		}
		typ, _ := o["resourceType"].(string)
		Validate(typ, o)
		out, err := Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Parse(out); err != nil {
			t.Fatalf("output can't be read back: %v", err)
		}
	})
}

func BenchmarkLoadDefinitions(b *testing.B) {
	types, all := Types, definitions
	for b.Loop() {
		Types, definitions = nil, map[string]*definition{}
		if err := loadDefinitions(definitionsText); err != nil {
			b.Fatal(err)
		}
	}
	Types, definitions = types, all
}
