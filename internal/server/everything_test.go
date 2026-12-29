package server_test

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// pages returns the entries of a Bundle and of all pages after it.
func (w *world) pages(path string) (entries []map[string]any) {
	w.t.Helper()
	for n := 0; path != ""; n++ {
		if n > 200 {
			w.t.Fatal("the pages never end")
		}
		b := w.want(w.do("GET", path, ""), 200).json(w.t)
		path = ""
		for _, l := range b["link"].([]any) {
			if l := l.(map[string]any); l["relation"] == "next" {
				path = strings.TrimPrefix(l["url"].(string), w.url)
			}
		}
		list, _ := b["entry"].([]any)
		for _, e := range list {
			entries = append(entries, e.(map[string]any))
		}
	}
	return entries
}

// everything returns the names of a patient's records, and of those that they refer to.
func (w *world) everything(patient, options string) (own, linked []string, warned bool) {
	w.t.Helper()
	for _, e := range w.pages("/aa/fhir/Patient/" + patient + "/$everything" + options) {
		x := e["resource"].(map[string]any)
		name := fmt.Sprint(x["resourceType"], "/", x["id"])
		switch mode := e["search"].(map[string]any)["mode"]; {
		case mode == "outcome":
			warned = true
		case mode == "match":
			own = append(own, name)
		case !slices.Contains(linked, name):
			linked = append(linked, name)
		}
	}
	return own, linked, warned
}

func TestEverything(t *testing.T) {
	w := start(t)
	accessRecords(w)
	const doc = "[Practitioner/doc]"
	check := func(options, want, wantLinked string) {
		t.Helper()
		own, linked, warned := w.everything("p1", options)
		if len(own) > 1 {
			if slices.Contains(own, "Patient/p1") && own[0] != "Patient/p1" {
				t.Errorf("%s: the patient is not first: %s", options, own)
			}
		}
		slices.Sort(own)
		if fmt.Sprint(own) != want || fmt.Sprint(linked) != wantLinked || warned {
			t.Errorf("%s: %s and %s (warned: %t), want %s and %s", options, own, linked, warned, want, wantLinked)
		}
	}
	// "both" belongs to p2 as well. "left" and "deleted-mine" are no longer hers.
	const all = "[Encounter/e1 Observation/arrived Observation/both Observation/mine Patient/p1]"
	check("", all, doc)
	for n := 1; n < 7; n++ {
		check(fmt.Sprint("?_count=", n), all, doc)
	}
	check("?_type=Observation", "[Observation/arrived Observation/both Observation/mine]", "[]")
	check("?_type=Patient&_count=1", "[Patient/p1]", "[]")
	check("?_type=Encounter,Practitioner", "[Encounter/e1]", "[]")
	check("?_type=Observation,Practitioner&_count=1", "[Observation/arrived Observation/both Observation/mine]", doc)

	// By the time of care. Records without a date are always there.
	w.want(w.do("PUT", "/aa/fhir/Observation/old", `{"resourceType":"Observation","id":"old","status":"final","code":{"text":"x"},"subject":{"reference":"Patient/p1"},"effectiveDateTime":"2020-05-01"}`), 201)
	const older = "[Encounter/e1 Observation/arrived Observation/both Observation/mine Observation/old Patient/p1]"
	check("?start=2020-05-01&end=2020-05-01", older, doc)
	check("?end=2020", older, doc)
	check("?start=2020-05-02", all, doc)
	check("?end=2020-04", all, doc)

	time.Sleep(5 * time.Millisecond)
	since := "?_since=" + url.QueryEscape(time.Now().Format(time.RFC3339Nano))
	check(since, "[]", "[]")
	w.want(w.do("PUT", "/aa/fhir/Observation/new", observationWith("new", "p1")), 201)
	check(since, "[Observation/new]", "[]")

	for path, status := range map[string]int{
		"Patient/p1/$everything?_since=2020":       400,
		"Patient/p1/$everything?start=x":           400,
		"Patient/p1/$everything?_type=No":          400,
		"Patient/p1/$everything?_count=0":          400,
		"Patient/p1/$everything?_count=1&_count=2": 400,
		"Patient/p1/$everything?name=x":            400,
		"Patient/p1/$everything?_cursor=x":         400,
		"Patient/p1/$everything?_cursor=" + base64.RawURLEncoding.EncodeToString([]byte("Observation/none")): 400,
		"Patient/p1/$everything?_cursor=" + base64.RawURLEncoding.EncodeToString([]byte("a/\x00")):           400,
		"Patient/none/$everything":     404,
		"Observation/mine/$everything": 404,
	} {
		w.want(w.do("GET", "/aa/fhir/"+path, ""), status)
	}
	w.want(w.do("POST", "/aa/fhir/Patient/p1/$everything", "{}"), 405)
	if got := statuses(t, w.want(w.bundle("batch", entry("", "GET", "Patient/p1/$everything", "")), 200)); got != "200" {
		t.Errorf("in a batch: %s", got)
	}
	w.want(w.do("PUT", "/aa/fhir/Patient/gone", `{"resourceType":"Patient","id":"gone"}`), 201)
	w.want(w.do("DELETE", "/aa/fhir/Patient/gone", ""), 204)
	w.want(w.do("GET", "/aa/fhir/Patient/gone/$everything", ""), 410)

	// Only the types that the token allows, and the answer says that something may be missing.
	w.token = w.tokenWith(map[string]any{"scope": "system/Patient.r system/Encounter.s"})
	own, linked, warned := w.everything("p1", "")
	if slices.Sort(own); fmt.Sprint(own, linked, warned) != "[Encounter/e1 Patient/p1] [] true" {
		t.Errorf("with few permissions: %s %s %t", own, linked, warned)
	}
	w.want(w.do("GET", "/aa/fhir/Patient/p1/$everything?_type=Observation", ""), 403)
	w.token = w.tokenWith(map[string]any{"scope": "system/Encounter.rs"})
	w.want(w.do("GET", "/aa/fhir/Patient/p1/$everything", ""), 403)
	if n := w.count(`SELECT count(*) FROM audit_event JOIN audit_patient USING (tenant_id, audit_id) WHERE action = 'everything' AND outcome = 'success' AND patient_id = 'p1'`); n < 10 {
		t.Errorf("the audit has %d", n)
	}
}

func observationWith(id, patient string) string {
	return strings.Replace(observation("Patient/"+patient, ""), "{", `{"id":"`+id+`",`, 1)
}

func TestTypeHistory(t *testing.T) {
	w := start(t)
	accessRecords(w)
	names := func(entries []map[string]any) (list []string) {
		for _, e := range entries {
			res := e["response"].(map[string]any)
			list = append(list, fmt.Sprint(e["fullUrl"], res["etag"], e["request"].(map[string]any)["method"], e["resource"] != nil))
		}
		return list
	}
	whole := names(w.pages("/aa/fhir/Observation/_history?_count=50"))
	if n := w.count(`SELECT count(*) FROM resource_version WHERE res_type = 'Observation'`); len(whole) != n || !strings.Contains(whole[0], "/Observation/deleted-") || !strings.HasSuffix(whole[0], "DELETEfalse") {
		t.Errorf("%d versions, want %d: %s", len(whole), n, whole)
	}
	for _, path := range []string{"?_count=1", "?_count=4", "?_since=2020-01-01T00:00:00Z&_count=3"} {
		if got := names(w.pages("/aa/fhir/Observation/_history" + path)); fmt.Sprint(got) != fmt.Sprint(whole) {
			t.Errorf("%s: %s\nwant %s", path, got, whole)
		}
	}
	// The same when many were saved at exactly the same time, as in a transaction.
	if _, err := w.admin.Exec(t.Context(), `UPDATE resource_version SET last_updated = '2026-01-01' WHERE res_type = 'Observation'`); err != nil {
		t.Fatal(err)
	}
	if got := names(w.pages("/aa/fhir/Observation/_history?_count=2")); len(got) != len(whole) || len(slices.Compact(slices.Sorted(slices.Values(got)))) != len(whole) {
		t.Errorf("at the same time: %s", got)
	}
	time.Sleep(5 * time.Millisecond)
	since := url.QueryEscape(time.Now().Format(time.RFC3339Nano))
	w.want(w.do("PUT", "/aa/fhir/Observation/mine", observationWith("mine", "p1")), 200)
	for _, path := range []string{"/aa/fhir/Observation/_history?_since=", "/aa/fhir/Observation/mine/_history?_since="} {
		if got := names(w.pages(path + since)); len(got) != 1 || !strings.HasSuffix(got[0], `/Observation/mineW/"2"PUTtrue`) {
			t.Errorf("%s: %s", path, got)
		}
	}
	if n := fmt.Sprint(w.want(w.do("GET", "/aa/fhir/Observation/mine/_history?_since="+since, ""), 200).json(t)["total"]); n != "1" {
		t.Errorf("total %s", n)
	}
	for _, bad := range []string{"?_since=2020", "?_before=1", "?_cursor=x", "?_count=0", "?code=x",
		"?_cursor=" + base64.RawURLEncoding.EncodeToString([]byte("1 1 a\x00")), "?_cursor=" + base64.RawURLEncoding.EncodeToString([]byte("9223372036854775807 1 a"))} {
		w.want(w.do("GET", "/aa/fhir/Observation/_history"+bad, ""), 400)
	}
	w.want(w.do("DELETE", "/aa/fhir/Observation/_history", ""), 405)
	w.token = w.tokenWith(map[string]any{"scope": "system/Observation.r"})
	w.want(w.do("GET", "/aa/fhir/Observation/_history", ""), 403)
}

func TestLimitedEverything(t *testing.T) {
	w := start(t)
	accessRecords(w)
	limitedCallers(t, w, func(t *testing.T, many bool) {
		for _, options := range []string{"", "?_count=1", "?_type=Observation"} {
			hidden, none := w.do("GET", "/aa/fhir/Patient/p2/$everything"+options, ""), w.do("GET", "/aa/fhir/Patient/none/$everything"+options, "")
			if hidden.StatusCode != 404 || answer(hidden) != answer(none) {
				t.Errorf("%s\nbut for a patient that does not exist: %s", answer(hidden), answer(none))
			}
		}
		for _, options := range []string{"", "?_count=1"} {
			own, linked, _ := w.everything("p1", options)
			slices.Sort(own)
			if got := fmt.Sprint(own, linked); !strings.HasPrefix(got, "[Encounter/e1 Observation/arrived Observation/mine Patient/p1]") {
				t.Errorf("everything: %s", got)
			}
		}
		// A page can't be used to ask whether a hidden record exists.
		at := func(name string) reply {
			return w.do("GET", "/aa/fhir/Patient/p1/$everything?_cursor="+base64.RawURLEncoding.EncodeToString([]byte(name)), "")
		}
		if a, b := at("Observation/theirs"), at("Observation/none"); a.StatusCode != 400 || answer(a) != answer(b) {
			t.Errorf("cursor: %s\nbut for a record that does not exist: %s", answer(a), answer(b))
		}

		// The history of a type has exactly the versions that the histories of its records have.
		for _, typ := range []string{"Observation", "Patient", "Encounter", "Task"} {
			var want, got []string
			for _, id := range []string{"p1", "p2", "p3", "e1", "e2", "mine", "theirs", "both", "both3", "nobody", "arrived", "left", "deleted-mine", "deleted-theirs", "task"} {
				if path := "/aa/fhir/" + typ + "/" + id + "/_history"; w.do("GET", path, "").StatusCode == 200 {
					for _, e := range w.pages(path) {
						want = append(want, fmt.Sprint(e))
					}
				}
			}
			for _, e := range w.pages("/aa/fhir/" + typ + "/_history?_count=2") {
				got = append(got, fmt.Sprint(e))
			}
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) || typ == "Observation" && len(got) < 4 {
				t.Errorf("history of %s:\n%s\nwant\n%s", typ, strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		}
	})
}
