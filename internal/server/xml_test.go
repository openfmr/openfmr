package server_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openfmr/openfmr/internal/fhir"
)

// TestXML does with XML what other tests do with JSON.
func TestXML(t *testing.T) {
	w := start(t)
	const sent, wanted = "Content-Type: application/fhir+xml", "Accept: application/fhir+xml"
	read := func(r reply) fhir.Object { // the answer, which has to be XML
		t.Helper()
		if typ := r.Header.Get("Content-Type"); typ != "application/fhir+xml; charset=utf-8" {
			t.Fatalf("Content-Type = %s: %s", typ, r.body)
		}
		o, issues, err := fhir.ParseXML(r.body)
		if err != nil || len(issues) > 0 {
			t.Fatalf("%v %v: %s", err, issues, r.body)
		}
		return o
	}
	patient := func(more string) string { return `<Patient xmlns="http://hl7.org/fhir">` + more + `</Patient>` }

	r := w.want(w.do("POST", "/aa/fhir/Patient", patient(`<name><family value="Müller"/></name>`), sent, wanted), 201)
	id := read(r)["id"].(string)
	path := "/aa/fhir/Patient/" + id
	if o := w.want(w.do("GET", path, ""), 200).json(t); o["name"].([]any)[0].(map[string]any)["family"] != "Müller" {
		t.Errorf("as JSON: %v", o)
	}
	for _, accept := range []string{"application/fhir+xml", "text/xml", "application/fhir+json;q=0.5, application/xml", "application/fhir+xml, */*;q=0.1"} {
		if o := read(w.want(w.do("GET", path, "", "Accept: "+accept), 200)); o["id"] != id {
			t.Errorf("%s: %v", accept, o)
		}
	}
	for _, accept := range []string{"*/*", "application/fhir+json, application/fhir+xml", "application/fhir+xml;q=0, application/fhir+json",
		"text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"} {
		w.want(w.do("GET", path, "", "Accept: "+accept), 200).json(t)
	}
	read(w.want(w.do("GET", path+"?_format=xml", "", "Accept: application/fhir+json"), 200))
	w.want(w.do("GET", path+"?_format=json", "", wanted), 200).json(t)
	w.want(w.do("GET", path, "", "Accept: application/fhir+xml;q=0"), 406).json(t)

	// Changing it, with the same checks of the version.
	if o := read(w.want(w.do("PUT", path, patient(`<id value="`+id+`"/><active value="true"/>`), sent, wanted, `If-Match: W/"1"`), 200)); o["active"] != true {
		t.Errorf("after PUT: %v", o)
	}
	read(w.want(w.do("PUT", path, patient(`<id value="`+id+`"/>`), sent, wanted, `If-Match: W/"1"`), 412))
	if o := read(w.want(w.do("PATCH", path, `[{"op":"replace","path":"/active","value":false}]`, "Content-Type: application/json-patch+json", wanted), 200)); o["active"] != false {
		t.Errorf("after PATCH: %v", o)
	}
	if o := read(w.want(w.do("GET", path+"/_history", "", wanted), 200)); len(o["entry"].([]any)) != 3 {
		t.Errorf("history: %v", o)
	}

	// Errors are XML too, also when it is not known who asks.
	wrong := patient(`<gender value="male"/><active value="true"/><birthdate value="Secret"/>`)
	bad := read(w.want(w.do("POST", "/aa/fhir/Patient", wrong, sent, wanted), 422))
	if b, _ := fhir.Marshal(bad); len(bad["issue"].([]any)) != 2 || strings.Contains(string(b), "Secret") || !strings.Contains(string(b), "wrong-order") {
		t.Errorf("errors: %s", b)
	}
	read(w.want(w.do("GET", path, "", wanted, "Authorization: "), 401))
	w.want(w.do("POST", "/aa/fhir/Patient", patient("<active>"), sent), 400).json(t)

	// Search, with the next page in the same format.
	w.want(w.do("POST", "/aa/fhir/Patient", patient(""), sent), 201)
	next := "/aa/fhir/Patient?_count=1&_format=xml"
	for page := range 2 {
		o := read(w.want(w.do("GET", next, ""), 200))
		if len(o["entry"].([]any)) != 1 {
			t.Fatalf("page %d: %v", page, o)
		}
		for _, l := range o["link"].([]any) {
			if l := l.(fhir.Object); l["relation"] == "next" {
				next = strings.TrimPrefix(l["url"].(string), w.url)
			}
		}
	}
	form := "Content-Type: application/x-www-form-urlencoded"
	read(w.want(w.do("POST", "/aa/fhir/Patient/_search", "_format=xml", form), 200))
	w.want(w.do("POST", "/aa/fhir/Patient/_search", "_format=ttl", form), 406)

	// Several changes at once.
	bundle := read(w.want(w.do("POST", "/aa/fhir", `<Bundle xmlns="http://hl7.org/fhir"><type value="transaction"/><entry><resource>`+
		`<Patient><active value="true"/></Patient></resource><request><method value="POST"/><url value="Patient"/></request></entry>`+
		`<entry><request><method value="GET"/><url value="Patient/`+id+`"/></request></entry></Bundle>`, sent, wanted), 200))
	if entries := bundle["entry"].([]any); len(entries) != 2 || entries[1].(fhir.Object)["resource"].(fhir.Object)["id"] != id {
		t.Errorf("transaction: %v", bundle)
	}

	if o := read(w.want(w.do("GET", "/aa/fhir/metadata", "", wanted), 200)); o["resourceType"] != "CapabilityStatement" {
		t.Errorf("metadata: %v", o["resourceType"])
	}

	// Another organisation does not have the record.
	read(w.want(w.do("GET", "/bb/fhir/Patient/"+id, "", wanted), 404))
}

func TestValidateXML(t *testing.T) {
	w := start(t)
	const sent = "Content-Type: application/fhir+xml"
	check := func(body string) string {
		t.Helper()
		var o struct {
			Issue []struct {
				Severity   string
				Expression []string
				Details    struct{ Coding []struct{ Code string } }
				Extension  []struct{ ValueInteger json.Number }
			}
		}
		if err := json.Unmarshal(w.want(w.do("POST", "/aa/fhir/Patient/$validate", body, sent), 200).body, &o); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, i := range o.Issue {
			if len(i.Extension) == 2 {
				got = append(got, i.Severity+" "+i.Details.Coding[0].Code+" "+i.Expression[0]+" "+string(i.Extension[0].ValueInteger)+":"+string(i.Extension[1].ValueInteger))
			}
		}
		return strings.Join(got, "\n")
	}
	const start = "<Patient xmlns=\"http://hl7.org/fhir\">\n"
	if got := check(start + `<active value="true"/></Patient>`); got != "" {
		t.Errorf("a valid record: %s", got)
	}
	if got, want := check(start+"<gender value=\"M\"/>\n <active value=\"true\"/></Patient>"),
		"error wrong-order Patient.active 3:2\nerror not-in-value-set Patient.gender 2:1"; got != want {
		t.Errorf("got\n%s, want\n%s", got, want)
	}
	inside := "<Parameters xmlns=\"http://hl7.org/fhir\"><parameter><name value=\"resource\"/>\n<resource><Patient><birthdate value=\"x\"/></Patient></resource></parameter></Parameters>"
	if got, want := check(inside), "error unknown-element Patient.birthdate 2:20"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	w.want(w.do("POST", "/aa/fhir/Patient/$validate", strings.Replace(inside, "<parameter>", "x<parameter>", 1), sent), 400)
}
