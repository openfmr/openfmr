package server_test

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/openfmr/openfmr/internal/store"
)

// export starts an export and returns the address of its status.
func (w *world) export(path string) string {
	w.t.Helper()
	r := w.want(w.do("GET", "/aa/fhir/"+path, "", "Prefer: respond-async"), 202)
	return strings.TrimPrefix(r.Header.Get("Content-Location"), w.url)
}

// exported returns the lines of all files of an export, by type. Deletions are under "deleted".
func (w *world) exported(status string) (map[string][]string, map[string]any) {
	w.t.Helper()
	r := w.want(w.do("GET", status, ""), 200)
	if got := r.Header.Get("Content-Type"); got != "application/json" {
		w.t.Errorf("the list of files is %s", got)
	}
	manifest := r.json(w.t)
	lines := map[string][]string{}
	for _, kind := range []string{"output", "deleted"} {
		for _, f := range manifest[kind].([]any) {
			f := f.(map[string]any)
			r := w.want(w.do("GET", strings.TrimPrefix(f["url"].(string), w.url), "", "Accept: application/fhir+ndjson"), 200)
			if got := r.Header.Get("Content-Type"); got != "application/fhir+ndjson" {
				w.t.Errorf("a file is %s", got)
			}
			list := strings.Split(strings.TrimSuffix(string(r.body), "\n"), "\n")
			if fmt.Sprint(len(list)) != fmt.Sprint(f["count"]) {
				w.t.Errorf("%v: %d lines", f, len(list))
			}
			typ := f["type"].(string)
			if kind == "deleted" {
				typ = kind
			}
			lines[typ] = append(lines[typ], list...)
		}
	}
	return lines, manifest
}

// names returns what is in an export, such as "Patient/p1", sorted.
func (w *world) names(lines map[string][]string) string {
	w.t.Helper()
	var names []string
	for typ, list := range lines {
		for _, line := range list {
			o := reply{body: []byte(line)}.json(w.t)
			if typ == "deleted" {
				names = append(names, "-"+o["entry"].([]any)[0].(map[string]any)["request"].(map[string]any)["url"].(string))
			} else {
				names = append(names, fmt.Sprint(o["resourceType"], "/", o["id"]))
			}
		}
	}
	slices.Sort(names)
	return strings.Join(names, " ")
}

func (w *world) importLines(tenant string, lines ...string) map[string]string {
	w.t.Helper()
	r := w.want(w.do("POST", "/"+tenant+"/fhir/$import", strings.Join(lines, "\n"), "Content-Type: application/fhir+ndjson"), 200)
	counts := map[string]string{}
	for _, p := range r.json(w.t)["parameter"].([]any) {
		p := p.(map[string]any)
		if p["name"] == "problems" {
			var all []string
			for _, i := range p["resource"].(map[string]any)["issue"].([]any) {
				all = append(all, i.(map[string]any)["diagnostics"].(string))
			}
			counts["problems"] = strings.Join(all, "\n")
		} else {
			counts[p["name"].(string)] = fmt.Sprint(p["valueInteger"])
		}
	}
	return counts
}

func summary(m map[string]string) string {
	return fmt.Sprint(m["created"], " ", m["updated"], " ", m["unchanged"], " ", m["failed"])
}

func pt(id, more string) string { return `{"resourceType":"Patient","id":"` + id + `"` + more + `}` }

func TestExportShowsOneMoment(t *testing.T) {
	w := start(t)
	defer func(n int) { store.BulkFileRecords = n }(store.BulkFileRecords)
	store.BulkFileRecords = 2
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		w.want(w.do("PUT", "/aa/fhir/Patient/"+id, pt(id, `,"multipleBirthInteger":1`)), 201)
	}
	w.want(w.do("PUT", "/aa/fhir/Basic/x", `{"resourceType":"Basic","id":"x","code":{"text":"line\nbreak"},"extension":[{"url":"http://example.org/n","valueDecimal":1.50}]}`), 201)
	w.want(w.do("DELETE", "/aa/fhir/Patient/e", ""), 204)
	w.want(w.do("PUT", "/bb/fhir/Patient/other", pt("other", "")), 201)

	status := w.export("$export")
	// None of this happened before the export.
	w.want(w.do("PUT", "/aa/fhir/Patient/a", pt("a", `,"multipleBirthInteger":2`)), 200)
	w.want(w.do("DELETE", "/aa/fhir/Patient/b", ""), 204)
	w.want(w.do("PUT", "/aa/fhir/Patient/f", pt("f", "")), 201)

	lines, manifest := w.exported(status)
	if got := w.names(lines); got != "Basic/x Patient/a Patient/b Patient/c Patient/d" {
		t.Errorf("exported %s", got)
	}
	if !strings.Contains(lines["Patient"][0], `"multipleBirthInteger":1`) || !strings.Contains(lines["Basic"][0], "1.50") {
		t.Errorf("exported %v", lines)
	}
	files := manifest["output"].([]any)
	if len(files) != 3 || files[0].(map[string]any)["type"] != "Patient" || manifest["requiresAccessToken"] != true ||
		manifest["request"] != w.url+"/aa/fhir/$export" {
		t.Errorf("list of files: %v", manifest)
	}

	// Another caller, another tenant and a deleted export.
	file := strings.TrimPrefix(files[0].(map[string]any)["url"].(string), w.url)
	me := w.token
	w.token = w.tokenWith(map[string]any{"sub": "somebody else"})
	for _, path := range []string{status, file} {
		w.want(w.do("GET", path, ""), 404)
		w.want(w.do("DELETE", status, ""), 404)
	}
	w.token = me
	w.want(w.do("GET", strings.Replace(file, "/aa/", "/bb/", 1), ""), 404)
	w.want(w.do("GET", status+"/99", ""), 404)
	w.want(w.do("GET", status+"/x", ""), 404)
	w.want(w.do("DELETE", status, ""), 202)
	w.want(w.do("GET", status, ""), 404)
	w.want(w.do("GET", file, ""), 404)
}

func TestExportOptions(t *testing.T) {
	w := start(t)
	accessRecords(w)
	for path, want := range map[string]string{
		"$export?_type=Encounter,Practitioner":                      "Encounter/e1 Encounter/e2 Practitioner/doc",
		"$export?_type=Encounter&_type=Practitioner":                "Encounter/e1 Encounter/e2 Practitioner/doc",
		"Patient/$export?_type=Encounter,Practitioner,Task":         "Encounter/e1 Encounter/e2",
		"$export?_type=Patient&_since=2999-01-01T00:00:00Z":         "",
		"$export?_type=Observation&_since=2020-01-01T00:00:00%2B05": "",
	} {
		if strings.Contains(path, "%2B05") {
			w.want(w.do("GET", "/aa/fhir/"+path, "", "Prefer: respond-async"), 400)
			continue
		}
		lines, _ := w.exported(w.export(path))
		if got := w.names(lines); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}

	// Since the time of an export, the next one has every later change, and the deletions.
	_, manifest := w.exported(w.export("$export?_type=Observation&_outputFormat=application/fhir%2Bndjson"))
	w.want(w.do("DELETE", "/aa/fhir/Observation/nobody", ""), 204)
	lines, _ := w.exported(w.export("$export?_type=Observation&_since=" + manifest["transactionTime"].(string)))
	if got := w.names(lines); !strings.Contains(got, "-Observation/nobody") || strings.Contains(got, " Observation/nobody") {
		t.Errorf("since the last export: %s", got)
	}

	for path, status := range map[string]int{
		"$export?_type=Nothing": 400, "$export?_type=": 400, "$export?_typeFilter=x": 400, "$export?_since=2026": 400, "$export?_outputFormat=csv": 400,
		"$export?_since=2026-01-01T00:00:00Z&_since=2026-01-01T00:00:00Z": 400, "Encounter/$export": 404, "Group/1/$export": 404, "_export": 404,
	} {
		if r := w.do("GET", "/aa/fhir/"+path, "", "Prefer: respond-async"); r.StatusCode != status {
			t.Errorf("%s: status %d, want %d: %s", path, r.StatusCode, status, r.body)
		}
	}
	w.want(w.do("GET", "/aa/fhir/$export", ""), 400) // no Prefer
	w.want(w.do("POST", "/aa/fhir/$export", "{}", "Prefer: respond-async"), 405)
	r := w.want(w.bundle("batch", entry("", "GET", "$export", ""), entry("", "POST", "$import", patient)), 200)
	if got := statuses(t, r); got != "400 400" {
		t.Errorf("in a batch: %s", got)
	}

	// Too many at a time.
	for range 20 {
		if r := w.do("GET", "/aa/fhir/$export?_type=Task", "", "Prefer: respond-async"); r.StatusCode == 429 {
			return
		}
	}
	t.Error("no limit on the number of exports")
}

func TestExportPermissions(t *testing.T) {
	w := start(t)
	accessRecords(w)
	full := w.token
	all := w.export("$export")
	for _, tt := range []struct{ scope, want string }{
		{"system/Encounter.rs system/Task.r", "Encounter/e1 Encounter/e2"},
		{"system/Practitioner.read", "Practitioner/doc"},
	} {
		w.token = w.tokenWith(map[string]any{"scope": tt.scope})
		lines, _ := w.exported(w.export("$export"))
		if got := w.names(lines); got != tt.want {
			t.Errorf("%s: %s", tt.scope, got)
		}
		w.want(w.do("GET", "/aa/fhir/$export?_type=Encounter,Patient", "", "Prefer: respond-async"), 403)
		// The files of an export that a stronger token of the same caller started.
		w.want(w.do("GET", all+"/1", ""), 403)
	}
	w.token = w.tokenWith(map[string]any{"scope": "openid"})
	w.want(w.do("GET", "/aa/fhir/$export", "", "Prefer: respond-async"), 403)

	// The audit has every patient whose records were sent.
	w.token = full
	lines, _ := w.exported(all)
	if len(lines) < 5 {
		t.Errorf("exported %v", lines)
	}
	if n := w.count(`SELECT count(DISTINCT patient_id) FROM audit_event JOIN audit_patient USING (tenant_id, audit_id)
		WHERE action = 'export' AND outcome = 'success' AND res_type = 'Observation' AND res_id = '` + all[strings.LastIndex(all, "/")+1:] + `'`); n != 3 {
		t.Errorf("%d patients in the audit, want 3", n)
	}
}

func TestLimitedExport(t *testing.T) {
	w := start(t)
	accessRecords(w)
	limitedCallers(t, w, func(t *testing.T, list bool) {
		want := "-Observation/deleted-mine Encounter/e1 Observation/arrived Observation/mine Patient/p1 Practitioner/doc"
		if list {
			want = strings.Replace(want, "Patient/p1", "Patient/p1 Patient/p3", 1)
		}
		status := w.export("$export?_since=2020-01-01T00:00:00Z")
		lines, _ := w.exported(status)
		if got := w.names(lines); got != want {
			t.Errorf("exported %s\nwant %s", got, want)
		}
		w.want(w.do("DELETE", status, ""), 202)
	})

	// Somebody who loses access can't download what was chosen before.
	w.allow("nurse", "p1")
	w.token = w.tokenWith(map[string]any{"scope": "user/*.cruds", "sub": "nurse"})
	status := w.export("$export?_type=Observation")
	w.want(w.do("GET", status+"/1", ""), 200)
	w.allow("nurse", "p3")
	w.want(w.do("GET", status+"/1", ""), 409)
	w.allow("nurse")
	w.want(w.do("GET", status+"/1", ""), 409)
}

// A file that can't be completed must not look complete.
func TestExportBreaksOff(t *testing.T) {
	w := start(t)
	var lines []string
	big := strings.Repeat("x", 100_000)
	for n := range 200 {
		lines = append(lines, pt(fmt.Sprintf("p%d", n), `,"name":[{"text":"`+big+`"}]`))
	}
	if got := summary(w.importLines("aa", lines...)); got != "200 0 0 0" {
		t.Fatal(got)
	}
	status := w.export("$export")
	r, _ := http.NewRequest("GET", w.url+status+"/1", nil)
	r.Header.Set("Authorization", "Bearer "+w.token)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body := bufio.NewReader(res.Body)
	if _, err := body.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	// The server waits for this slow reader, without a transaction. Meanwhile the last record goes.
	if n := w.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND usename = 'openfmr_app' AND xact_start IS NOT NULL`); n != 0 {
		t.Errorf("%d transactions while the caller reads", n)
	}
	if _, err := w.admin.Exec(t.Context(), `DELETE FROM resource WHERE id = 'p199'`); err != nil {
		t.Fatal(err)
	}
	if n, err := io.Copy(io.Discard, body); err == nil {
		t.Errorf("the file ended normally after %d bytes", n)
	}
}

func TestImport(t *testing.T) {
	w := start(t)
	file := []string{
		pt("a", `,"meta":{"versionId":"7","lastUpdated":"2020-01-01T00:00:00Z","tag":[{"code":"x"}]},"multipleBirthInteger":1`),
		"",
		pt("b", "") + "\r",
		`{"resourceType":"Observation","id":"o","status":"final","code":{"text":"x"},"subject":{"reference":"Patient/a"},"valueQuantity":{"value":1.50}}`,
	}
	if got := summary(w.importLines("aa", file...)); got != "3 0 0 0" {
		t.Errorf("first time: %s", got)
	}
	if got := summary(w.importLines("aa", file...)); got != "0 0 3 0" {
		t.Errorf("again: %s", got)
	}
	file[0] = strings.Replace(file[0], `Integer":1`, `Integer":2`, 1)
	file[3] = strings.Replace(file[3], `1.50`, `1.5`, 1) // less precise, so not the same
	if got := summary(w.importLines("aa", file...)); got != "0 2 1 0" {
		t.Errorf("changed: %s", got)
	}
	if r := w.want(w.do("GET", "/aa/fhir/Patient/a", ""), 200); r.Header.Get("ETag") != `W/"2"` || !strings.Contains(string(r.body), `"tag"`) {
		t.Errorf("saved %s", r.body)
	}
	// It is found by a search at once.
	if got, _, _ := w.found("/aa/fhir/Observation?patient=a"); len(got) != 1 {
		t.Errorf("found %v", got)
	}

	// Bad lines are named, and the good ones around them are saved.
	got := w.importLines("aa",
		pt("c", ""),
		pt("d", `,"gender":"nonsense"`),
		`{"resourceType":"Patient"}`,
		`{"resourceType":"Observation","id":"lost","status":"final","code":{"text":"x"},"subject":{"reference":"Patient/none"}}`,
		`not json`,
		`{"resourceType":"Thing","id":"x"}`,
		pt("big", `,"name":[{"text":"`+strings.Repeat("x", 3<<20)+`"}]`),
		pt("e", ""),
	)
	if summary(got) != "2 0 0 6" {
		t.Errorf("counts %v", got)
	}
	for _, line := range []string{"line 2: Patient.gender", "line 3: every record needs", "line 4: it refers to a Patient", "line 5: ", "line 6: ", "line 7: the body is larger"} {
		if !strings.Contains(got["problems"], line) {
			t.Errorf("no %q in %s", line, got["problems"])
		}
	}
	if strings.Contains(got["problems"], "nonsense") {
		t.Errorf("content in %s", got["problems"])
	}
	w.want(w.do("GET", "/aa/fhir/Patient/e", ""), 200)
	w.want(w.do("GET", "/bb/fhir/Patient/e", ""), 404)
	if n := w.count(`SELECT count(*) FROM audit_event WHERE action = 'import' AND outcome = 'error'`); n != 6 {
		t.Errorf("%d errors in the audit, want 6", n)
	}
	if n := w.count(`SELECT count(*) FROM audit_event WHERE action = 'import' AND outcome = 'success' AND res_type = 'Patient' AND res_id = 'a'`); n != 3 {
		t.Errorf("%d audit records for Patient/a, want 3", n)
	}

	defer func(n int) { store.BulkFileRecords = n }(store.BulkFileRecords)
	store.BulkFileRecords = 2
	w.want(w.do("POST", "/aa/fhir/$import", strings.Join([]string{pt("x", ""), pt("y", ""), pt("z", "")}, "\n"), "Content-Type: application/fhir+ndjson"), 413)
	w.want(w.do("POST", "/aa/fhir/$import", pt("x", "")), 415)
	w.want(w.do("POST", "/aa/fhir/$import", "x", "Content-Type: application/fhir+ndjson", "Content-Encoding: gzip"), 415)
	w.want(w.do("GET", "/aa/fhir/$import", ""), 405)
}

func TestImportPermissions(t *testing.T) {
	w := start(t)
	accessRecords(w)
	w.token = w.tokenWith(map[string]any{"scope": "system/Patient.cu system/Encounter.c"})
	if got := summary(w.importLines("aa", pt("new", ""), `{"resourceType":"Encounter","id":"e","status":"finished","class":{"code":"A"}}`)); got != "1 0 0 1" {
		t.Errorf("counts %s", got)
	}
	limitedCallers(t, w, func(t *testing.T, _ bool) {
		obs := func(id, of string) string {
			return strings.Replace(observation("Patient/"+of, `,"note":[{"text":"`+t.Name()+`"}]`), "{", `{"id":"`+id+`",`, 1)
		}
		// Hidden and missing records give the same answer.
		got := w.importLines("aa", obs("mine", "p1"), obs("theirs", "p1"), obs("missing", "p1"), obs("arrived", "p2"), pt("p2", ""), pt("p9", ""))
		if summary(got) != "0 1 0 5" {
			t.Errorf("counts %v", got)
		}
		problems := strings.Split(got["problems"], "\n")
		if len(problems) != 5 || strings.TrimPrefix(problems[0], "line 2") != strings.TrimPrefix(problems[1], "line 3") ||
			strings.TrimPrefix(problems[3], "line 5") != strings.TrimPrefix(problems[4], "line 6") {
			t.Errorf("a hidden record can be told from a missing one: %q", problems)
		}
	})
}

// Everything that is exported can be imported again, and is then the same.
func TestExportThenImport(t *testing.T) {
	w := start(t)
	accessRecords(w)
	lines, manifest := w.exported(w.export("$export"))
	for _, f := range manifest["output"].([]any) {
		typ := f.(map[string]any)["type"].(string)
		if got := w.importLines("bb", lines[typ]...); got["created"] != fmt.Sprint(len(lines[typ])) {
			t.Errorf("%s: %v", typ, got)
		}
		if got := w.importLines("aa", lines[typ]...); got["unchanged"] != fmt.Sprint(len(lines[typ])) {
			t.Errorf("%s in the same tenant: %v", typ, got)
		}
	}
}

func TestImportBreaksOff(t *testing.T) {
	w := start(t)
	in, out := io.Pipe()
	go func() {
		fmt.Fprintln(out, pt("a", ""))
		fmt.Fprint(out, pt("b", "")) // complete by chance, but the file is not
		out.CloseWithError(io.ErrUnexpectedEOF)
	}()
	r, _ := http.NewRequest("POST", w.url+"/aa/fhir/$import", in)
	r.Header.Set("Authorization", "Bearer "+w.token)
	r.Header.Set("Content-Type", "application/fhir+ndjson")
	if res, err := http.DefaultClient.Do(r); err == nil {
		res.Body.Close()
		if res.StatusCode == 200 {
			t.Error("a broken file was accepted")
		}
	}
	w.want(w.do("GET", "/aa/fhir/Patient/b", ""), 404)
}
