package server_test

import (
	"fmt"
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	w := start(t)
	const path = "/aa/fhir/Patient/$validate"
	const other = "http://example.org/fhir/StructureDefinition/national-patient"
	const base = "http://hl7.org/fhir/StructureDefinition/Patient"
	wrap := func(more string) string {
		return `{"resourceType":"Parameters","parameter":[` + more + `{"name":"resource","resource":{"resourceType":"Patient"}}]}`
	}
	const styled = `{"status":"generated","div":"<div xmlns=\"http://www.w3.org/1999/xhtml\"><p style=\"background: url(x.png)\">x</p></div>"}`
	tests := []struct {
		name, path, body string
		status           int
		want             string // each issue's severity, code and paths
	}{
		{"valid", path, `{"resourceType":"Patient"}`, 200, ""},
		{"not valid", path, `{"resourceType":"Patient","gender":"Secret"}`, 200, "error invalid [Patient.gender]"},
		{"other type", path, `{"resourceType":"Group"}`, 200, "error invalid [resourceType]"},
		{"style that is not saved", path, `{"resourceType":"Patient","text":` + styled + `}`, 200, "warning business-rule [Patient.text.div]"},
		{"error beside such a style", path, `{"resourceType":"Patient","text":` + styled + `,"contact":[{"gender":"male"}]}`, 200, "error invalid [Patient.contact[0]]\nwarning business-rule [Patient.text.div]"},
		{"script after such a style", path, `{"resourceType":"Patient","text":` + strings.Replace(styled, "</div>", "<script>x</script></div>", 1) + `}`, 200, "error invalid [Patient.text.div]"},
		{"value too long to search", path, `{"resourceType":"Patient","identifier":[{"value":"` + strings.Repeat("x", 5000) + `"}]}`, 200, "warning business-rule [Patient]"},
		{"unknown patient", "/aa/fhir/Observation/$validate", `{"resourceType":"Observation","status":"final","code":{"text":"x"},"subject":{"reference":"Patient/none"}}`, 200, ""},
		{"names a profile", path, `{"resourceType":"Patient","meta":{"profile":["` + base + `","` + other + `"]}}`, 200, "warning not-supported [Patient.meta.profile[1]]"},
		{"names a profile inside", "/aa/fhir/Bundle/$validate", `{"resourceType":"Bundle","type":"collection","entry":[{"fullUrl":"urn:uuid:3f0c3b8e-0000-4000-8000-000000000001","resource":{"resourceType":"Patient","meta":{"profile":["` + other + `"]}}}]}`, 200, "warning not-supported [Bundle.entry[0].resource.meta.profile[0]]"},
		{"in Parameters", path, wrap(""), 200, ""},
		{"base profile", path + "?profile=" + base + "%7C4.0.1", `{"resourceType":"Patient"}`, 200, ""},
		{"base profile in Parameters", path, wrap(`{"name":"profile","valueUri":"` + base + `"},`), 200, ""},

		{"other profile", path + "?profile=" + other, `{"resourceType":"Patient"}`, 400, "error not-supported"},
		{"other profile in Parameters", path, wrap(`{"name":"profile","valueUri":"` + other + `"},`), 400, "error not-supported"},
		{"other version", path + "?profile=" + base + "%7C5.0.0", `{"resourceType":"Patient"}`, 400, "error not-supported"},
		{"mode", path + "?mode=create", `{"resourceType":"Patient"}`, 400, "error not-supported"},
		{"unknown parameter", path + "?proflie=x", `{"resourceType":"Patient"}`, 400, "error not-supported"},
		{"two resources", path, wrap(`{"name":"resource","resource":{"resourceType":"Patient"}},`), 400, "error invalid"},
		{"no resource", path, `{"resourceType":"Parameters"}`, 400, "error invalid"},
		{"odd Parameters", path, `{"resourceType":"Parameters","parameter":[1]}`, 400, "error not-supported"},
		{"bad JSON", path, `{`, 400, "error structure"},
		{"saved record", "/aa/fhir/Patient/x/$validate", `{"resourceType":"Patient"}`, 404, "error not-supported"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := w.want(w.do("POST", tt.path, tt.body), tt.status)
			if strings.Contains(string(r.body), "Secret") {
				t.Error("the answer repeats a value")
			}
			var got []string
			note := false
			for _, i := range r.json(t)["issue"].([]any) {
				i := i.(map[string]any)
				if i["severity"] == "information" {
					note = true
					continue
				}
				s := fmt.Sprint(i["severity"], " ", i["code"])
				if i["expression"] != nil {
					s += fmt.Sprint(" ", i["expression"])
				}
				got = append(got, s)
			}
			if strings.Join(got, "\n") != tt.want {
				t.Errorf("issues = %q, want %q; %s", got, tt.want, r.body)
			}
			if note != (tt.status == 200) {
				t.Errorf("says what was not checked = %v", note)
			}
		})
	}

	many := `{"resourceType":"Patient"`
	for i := range 30 {
		many += fmt.Sprintf(`,"x%d":1`, i)
	}
	if r := w.want(w.do("POST", path, many+"}"), 200); !strings.Contains(string(r.body), "only the first 20") {
		t.Errorf("it doesn't say that the list is cut: %s", r.body)
	}
	w.want(w.do("GET", path, ""), 405)

	w.want(w.do("POST", "/aa/fhir/Patient", `{"resourceType":"Patient","text":`+styled+`}`), 422)

	if n := w.count(`SELECT count(*) FROM resource`); n != 0 {
		t.Errorf("$validate saved %d records", n)
	}
	if n := w.count(`SELECT count(*) FROM audit_event WHERE action = 'validate' AND outcome = 'success'`); n != 14 {
		t.Errorf("audit records = %d, want 14", n)
	}
	w.token = w.tokenWith(map[string]any{"scope": "system/Patient.rs system/Observation.c"})
	w.want(w.do("POST", path, `{"resourceType":"Patient"}`), 403)
}
