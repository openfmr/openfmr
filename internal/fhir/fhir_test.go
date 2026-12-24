package fhir

import (
	"strings"
	"testing"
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
		{"contained", `,"contained":[{"resourceType":"Organization","id":"o"}]`, ""},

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
		{"script in contained narrative", `,"contained":[{"resourceType":"Organization","text":{"status":"generated","div":"<div ` + ns + `><script>x</script></div>"}}]`, "Patient.contained[0].text.div"},
		{"two divs", `,"text":{"status":"generated","div":"<div ` + ns + `>x</div><div ` + ns + `>x</div>"}`, "Patient.text.div"},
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

// Every type named in the table must be defined, or its content would go unchecked.
func TestDefinitionsAreComplete(t *testing.T) {
	for typ, elements := range definitions {
		for name, e := range elements {
			if primitives[e.typ] == nil && definitions[e.typ] == nil && e.typ != "Any" && e.typ != "Resource" {
				t.Errorf("%s.%s has unknown type %s", typ, name, e.typ)
			}
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(`{"resourceType":"Patient","name":[{"given":[null]}],"x":1.0e2}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		o, err := Parse(b)
		if err != nil {
			return
		}
		Validate("Patient", o)
		out, err := Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Parse(out); err != nil {
			t.Fatalf("output can't be read back: %v", err)
		}
	})
}
