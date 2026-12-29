package packages

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type entry struct{ name, content string }

func write(t *testing.T, entries ...entry) string {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for _, e := range entries {
		if err := w.WriteHeader(&tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.content)); err != nil {
			t.Fatal(err)
		}
	}
	w.Close()
	z.Close()
	path := filepath.Join(t.TempDir(), "p.tgz")
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func about(fields string) entry {
	return entry{"package/package.json", `{"name":"org.example","version":"1.0.0"` + fields + `}`}
}

func TestOpen(t *testing.T) {
	const r4 = `,"fhirVersions":["4.0.1"]`
	tests := []struct {
		name, fields, want string // want is part of the error
	}{
		{"R4", r4, ""},
		{"R4 among others", `,"fhirVersions":["5.0.0","4.0.1"]`, ""},
		{"old name", `,"fhir-version-list":["4.0.1"]`, ""},
		{"only the dependency says R4", `,"dependencies":{"hl7.fhir.r4.core":"4.0.1"}`, ""},
		{"R5", `,"fhirVersions":["5.0.0"]`, `FHIR version "5.0.0"`},
		{"R4B", `,"fhirVersions":["4.3.0"]`, `FHIR version "4.3.0"`},
		{"no FHIR version", ``, "FHIR version"},
		{"name with a path", r4 + `,"name":"../x"`, "no valid name"},
		{"FHIR itself", r4 + `,"name":"hl7.fhir.r4.core"`, "built in"},
		{"bad dependency", r4 + `,"dependencies":{"x":"a b"}`, "dependency"},
		{"not JSON", `,`, "package.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Open(write(t, about(tt.fields)))
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}

	f, err := Open(write(t, entry{"package/a.json", "{}"}, about(r4+`,"dependencies":{"hl7.fhir.r4.core":"4.0.1","b":"1.0.x","a":"2.0.0"}`)))
	if err != nil || len(f.Dependencies) != 2 || f.Dependencies[0].String() != "a@2.0.0" || f.Dependencies[1].String() != "b@1.0.x" {
		t.Errorf("dependencies = %v, %v", f, err)
	}
	if _, err := Open(write(t, entry{"other/package.json", "{}"})); err == nil {
		t.Error("a file without package/package.json was accepted")
	}
	text := filepath.Join(t.TempDir(), "x.tgz")
	os.WriteFile(text, []byte("hello"), 0o600)
	if _, err := Open(text); err == nil || !strings.Contains(err.Error(), "not a .tgz") {
		t.Errorf("text file: %v", err)
	}
}

func read(t *testing.T, path string) (list []Definition, err error) {
	t.Helper()
	f, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for d, err := range f.Definitions() {
		if err != nil {
			return list, err
		}
		list = append(list, d)
	}
	return list, nil
}

func TestDefinitions(t *testing.T) {
	const profile = `{"resourceType":"StructureDefinition","url":"http://x/p","version":"1","type":"Patient"}`
	list, err := read(t, write(t, about(`,"fhirVersions":["4.0.1"]`),
		entry{"package/p.json", "\uFEFF" + profile},
		entry{"./package/v.json", `{"resourceType":"ValueSet","url":"http://x/v"}`},
		entry{"package/c.json", `{"resourceType":"CodeSystem","url":"http://x/c"}`},
		entry{"package/broken.json", `{`},
		entry{"package/nameless.json", `{"resourceType":"ValueSet"}`},
		entry{"package/untyped.json", `{"resourceType":"StructureDefinition","url":"http://x/u"}`},
		entry{"package/s.json", `{"resourceType":"SearchParameter","url":"http://x/s","type":"token"}`},
		// None of these are definitions.
		entry{"package/.index.json", `{"files":[]}`},
		entry{"package/example/e.json", profile},
		entry{"package/../../e.json", profile},
		entry{"package/p.xml", `<x/>`},
	))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range list {
		got = append(got, strings.Join([]string{d.Kind, d.URL, d.Version, d.Type, d.Name, d.Skipped}, "|"))
	}
	want := []string{
		"StructureDefinition|http://x/p|1|Patient|p.json|",
		"ValueSet|http://x/v|||v.json|",
		"CodeSystem|http://x/c|||c.json|",
		"||||broken.json|is not valid JSON",
		"||||nameless.json|has no url, so nothing can refer to it",
		"||||untyped.json|does not say which type it describes",
		"SearchParameter|http://x/s|||s.json|",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(list) > 0 && string(list[0].Content) != profile {
		t.Errorf("content = %s", list[0].Content)
	}
}

// A package that is damaged, cut off or too large must never look like a complete one.
func TestIncompletePackages(t *testing.T) {
	entries := []entry{about(`,"fhirVersions":["4.0.1"]`)}
	for _, name := range []string{"a", "b", "c"} {
		entries = append(entries, entry{"package/" + name + ".json", `{"resourceType":"ValueSet","url":"http://x/` + name + `"}`})
	}
	path := write(t, entries...)
	defer func(file, all int64) { maxFile, maxUnpacked = file, all }(maxFile, maxUnpacked)
	maxFile = 10
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("large file: %v", err)
	}
	maxFile = 1 << 20
	for size := int64(1024); size <= 4096; size += 256 { // each file takes 1,024 bytes
		maxUnpacked = size
		if list, err := read(t, path); err == nil || !strings.Contains(err.Error(), "too large") {
			t.Errorf("limit %d: %d definitions, %v", size, len(list), err)
		}
	}
	maxUnpacked = 1 << 20

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b[:len(b)*2/3], 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := Open(path); err == nil {
		for _, e := range f.Definitions() {
			err = e
		}
		if err == nil {
			t.Error("a cut off file was read without an error")
		}
	}
}

func TestResolve(t *testing.T) {
	versions := []string{"1.0.2", "1.0.10", "1.0.11-ballot", "1.1.0", "2.0.0-ballot"}
	for want, expected := range map[string]string{
		"1.0.2": "1.0.2", "1.0.x": "1.0.10", "1.0.11-ballot": "1.0.11-ballot",
		"1.0.3": "", "2.0.x": "", "1.0": "", "current": "",
	} {
		if got := Resolve(want, versions); got != expected {
			t.Errorf("Resolve(%s) = %q, want %q", want, got, expected)
		}
	}
}

func TestParseID(t *testing.T) {
	for s, ok := range map[string]bool{
		"hl7.fhir.uv.ips@1.1.0": true, "a#1.0.0-ballot": true, "a": false, "a@": false, "@1": false, "a@1@2": false, "a b@1": false,
	} {
		if id, err := ParseID(s); (err == nil) != ok {
			t.Errorf("%q = %v, %v", s, id, err)
		}
	}
}
