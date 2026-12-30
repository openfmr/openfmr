package server_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openfmr/openfmr/internal/packages"
	"github.com/openfmr/openfmr/internal/store"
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
		{"names a profile", path, `{"resourceType":"Patient","meta":{"profile":["` + base + `","` + other + `"]}}`, 200, "warning not-supported [Patient]"},
		{"names a profile inside", "/aa/fhir/Bundle/$validate", `{"resourceType":"Bundle","type":"collection","entry":[{"fullUrl":"urn:uuid:3f0c3b8e-0000-4000-8000-000000000001","resource":{"resourceType":"Patient","meta":{"profile":["` + other + `"]}}}]}`, 200, "warning not-supported [Bundle.entry[0].resource]"},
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

// addPackage makes a package from definitions, and lets a tenant use it.
func (w *world) addPackage(tenant, name string, definitions ...string) {
	w.t.Helper()
	path := filepath.Join(w.t.(*testing.T).TempDir(), "p.tgz")
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	archive := tar.NewWriter(z)
	for i, content := range append([]string{`{"name":"` + name + `","version":"1.0.0","fhirVersions":["4.0.1"]}`}, definitions...) {
		file := "package/package.json"
		if i > 0 {
			file = fmt.Sprintf("package/%d.json", i)
		}
		if err := archive.WriteHeader(&tar.Header{Name: file, Mode: 0o600, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			w.t.Fatal(err)
		}
		if _, err := archive.Write([]byte(content)); err != nil {
			w.t.Fatal(err)
		}
	}
	if err := errors.Join(archive.Close(), z.Close(), os.WriteFile(path, b.Bytes(), 0o600)); err != nil {
		w.t.Fatal(err)
	}
	f, err := packages.Open(path)
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := store.AddPackages(w.t.Context(), w.admin, []*packages.File{f}, false); err != nil {
		w.t.Fatal(err)
	}
	if err := store.UsePackage(w.t.Context(), w.admin, tenant, f.ID); err != nil {
		w.t.Fatal(err)
	}
}

func TestProfiles(t *testing.T) {
	w := start(t)
	const national = "http://example.org/fhir/StructureDefinition/national-patient"
	definition := func(url, element string) string {
		return `{"resourceType":"StructureDefinition","url":"` + url + `","version":"1.0","type":"Patient","snapshot":{"element":[{"path":"Patient"},` + element + `]}}`
	}
	w.addPackage("aa", "example.national", definition(national, `{"path":"Patient.birthDate","min":1,"max":"1"},{"path":"Patient.gender","min":0,"max":"1","binding":{"strength":"required","valueSet":"http://example.org/list"}}`))
	w.addPackage("bb", "example.other", definition(national, `{"path":"Patient.name","min":1,"max":"*"}`))

	// Those with a token see which profiles there are, and only of their own tenant.
	w.addPackage("bb", "example.more", `{"resourceType":"StructureDefinition","url":"http://example.org/only-bb","type":"Observation","derivation":"constraint"}`,
		`{"resourceType":"StructureDefinition","url":"http://example.org/new-type","type":"Patient","derivation":"specialization"}`)
	profiles := func(tenant string, headers ...string) string {
		var list []string
		body := w.want(w.do("GET", "/"+tenant+"/fhir/metadata", "", headers...), 200).json(t)
		for _, one := range body["rest"].([]any)[0].(map[string]any)["resource"].([]any) {
			one := one.(map[string]any)
			if one["supportedProfile"] != nil {
				list = append(list, fmt.Sprint(one["type"], one["supportedProfile"]))
			}
		}
		return strings.Join(list, " ")
	}
	for tenant, want := range map[string]string{"aa": "Patient[" + national + "]", "bb": "Observation[http://example.org/only-bb] Patient[" + national + "]"} {
		if got := profiles(tenant); got != want {
			t.Errorf("profiles of %s in /metadata = %s, want %s", tenant, got, want)
		}
	}
	if got := profiles("aa", "Authorization: Bearer x"); got != "" {
		t.Errorf("/metadata shows the profiles of a tenant to anybody: %s", got)
	}

	// A tenant can say which definition of a server it follows. Nobody else sees or gets that claim.
	follows := func(tenant string, headers ...string) string {
		return fmt.Sprint(w.want(w.do("GET", "/"+tenant+"/fhir/metadata", "", headers...), 200).json(t)["instantiates"])
	}
	const definitionOfServer = "http://example.org/CapabilityStatement/server"
	if got := follows("aa"); got != "<nil>" {
		t.Errorf("a tenant claims %s because of its package", got)
	}
	if err := store.ChangeTenant(t.Context(), w.admin, "aa", store.TenantChange{Follows: &[]string{definitionOfServer}}); err != nil {
		t.Fatal(err)
	}
	if a, b, public := follows("aa"), follows("bb"), follows("aa", "Authorization: Bearer x"); a != "["+definitionOfServer+"]" || b != "<nil>" || public != "<nil>" {
		t.Errorf("instantiates = %s, of another tenant %s, without a token %s", a, b, public)
	}
	// It can show all this to everybody. That changes nothing for others, and ends when it is suspended.
	token := w.token
	w.token = ""
	anybody := func(tenant string) string {
		return strings.ReplaceAll(string(w.want(w.do("GET", "/"+tenant+"/fhir/metadata", ""), 200).body), "/"+tenant+"/", "/x/")
	}
	set := func(tenant string, c store.TenantChange) {
		if err := store.ChangeTenant(t.Context(), w.admin, tenant, c); err != nil {
			t.Fatal(err)
		}
	}
	unknown := anybody("nobody")
	if anybody("aa") != unknown || strings.Contains(unknown, "national-patient") {
		t.Error("/metadata tells anybody whether a tenant exists")
	}
	set("aa", store.TenantChange{PublicMetadata: new(true)})
	for _, headers := range [][]string{nil, {"Authorization: Bearer x"}} {
		if got := follows("aa", headers...) + profiles("aa", headers...); got != "["+definitionOfServer+"]Patient["+national+"]" {
			t.Errorf("a public /metadata shows %s", got)
		}
	}
	w.want(w.do("GET", "/aa/fhir/Patient", ""), 401)
	if anybody("bb") != unknown {
		t.Error("another tenant is public too")
	}
	set("aa", store.TenantChange{Suspended: new(true)})
	if anybody("aa") != unknown {
		t.Error("/metadata of a suspended tenant shows that it exists")
	}
	set("aa", store.TenantChange{Suspended: new(false), PublicMetadata: new(false)})
	if anybody("aa") != unknown {
		t.Error("/metadata is still public")
	}
	w.token = token

	const good = `{"resourceType":"Patient","meta":{"profile":["` + national + `"]},"birthDate":"2000-01-01"}`
	const bad = `{"resourceType":"Patient","meta":{"profile":["` + national + `"]}}`
	const unnamed = `{"resourceType":"Patient"}`
	validate := func(tenant, query, body, want string) {
		t.Helper()
		r := w.want(w.do("POST", "/"+tenant+"/fhir/Patient/$validate"+query, body), 200)
		var got []string
		for _, i := range r.json(t)["issue"].([]any) {
			if i := i.(map[string]any); i["severity"] != "information" {
				got = append(got, fmt.Sprint(i["severity"], " ", i["code"], " ", i["expression"]))
			}
		}
		if strings.Join(got, "\n") != want {
			t.Errorf("%s%s %s: %q, want %q: %s", tenant, query, body, got, want, r.body)
		}
	}
	for range 2 { // the second time from memory
		validate("aa", "", good, "")
		validate("aa", "", bad, "error invalid [Patient.birthDate]")
		validate("aa", "?profile="+national, unnamed, "error invalid [Patient.birthDate]")
		validate("aa", "?profile="+national+"%7C1.0", unnamed, "error invalid [Patient.birthDate]")
		validate("aa", "", unnamed, "")
		validate("aa", "", strings.Replace(good, "}", `},"gender":"male"`, 1), "warning not-supported [Patient.gender]")
		validate("aa", "", strings.Replace(bad, "}", `},"gender":"x"`, 1), "error invalid [Patient.gender]\nwarning incomplete <nil>")
		// The same address means something else for another tenant.
		validate("bb", "", good, "error invalid [Patient.name]")
	}
	w.want(w.do("POST", "/aa/fhir/Patient/$validate?profile="+national+"%7C2.0", unnamed), 400)

	// Normally such a record is saved. The tenant can choose to refuse it.
	w.want(w.do("POST", "/aa/fhir/Patient", bad), 201)
	if err := store.RefuseProfileErrors(t.Context(), w.admin, "aa", true); err != nil {
		t.Fatal(err)
	}
	before := w.count(`SELECT count(*) FROM resource`)
	if r := w.want(w.do("POST", "/aa/fhir/Patient", bad), 422); !strings.Contains(string(r.body), "Patient.birthDate") {
		t.Errorf("it doesn't say what is wrong: %s", r.body)
	}
	w.want(w.do("PUT", "/aa/fhir/Patient/x", strings.Replace(bad, "{", `{"id":"x",`, 1)), 422)
	if r := w.bundle("transaction", entry("", "POST", "Patient", good), entry("", "POST", "Patient", bad)); r.StatusCode != 422 || !strings.Contains(string(r.body), "Bundle.entry[1].resource.birthDate") {
		t.Errorf("transaction: status %d: %s", r.StatusCode, r.body)
	}
	if n := w.count(`SELECT count(*) FROM resource`); n != before {
		t.Errorf("%d refused records were saved", n-before)
	}
	w.want(w.do("POST", "/aa/fhir/Patient", good), 201)
	w.want(w.do("POST", "/aa/fhir/Patient", unnamed), 201)
	w.want(w.do("POST", "/aa/fhir/Patient", strings.Replace(bad, "national", "unknown", 1)), 201)
	w.want(w.do("POST", "/bb/fhir/Patient", good), 201)

	// A change of packages works at once, also for what is in memory.
	if err := store.StopPackage(t.Context(), w.admin, "aa", packages.ID{Name: "example.national", Version: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	w.want(w.do("POST", "/aa/fhir/Patient", bad), 201)
	w.want(w.do("POST", "/aa/fhir/Patient/$validate?profile="+national, unnamed), 400)
	if n := w.count(`SELECT count(*) FROM audit_event WHERE action = 'package-check'`); n != 1 {
		t.Errorf("the audit has %d changes of the setting, want 1", n)
	}
}
