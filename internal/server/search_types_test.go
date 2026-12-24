package server_test

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/store"
)

// TestSearchOtherTypes has expectations written by hand from the FHIR specification.
func TestSearchOtherTypes(t *testing.T) {
	normal := store.MaxLinked
	defer func() { store.MaxLinked = normal }()
	w := start(t)
	for _, id := range []string{"p1", "p2"} {
		w.want(w.do("PUT", "/aa/fhir/Patient/"+id, `{"resourceType":"Patient","id":"`+id+`"}`), 201)
	}
	for path, fields := range map[string]string{
		"Patient/p1":                `"name":[{"family":"Rai"}],"managingOrganization":{"reference":"Organization/org1"}`,
		"Patient/p2":                `"link":[{"other":{"reference":"Patient/p1"},"type":"seealso"}]`,
		"Organization/org1":         `"name":"City Clinic"`,
		"Practitioner/d1":           `"name":[{"family":"Sharma"}]`,
		"Encounter/e1":              `"status":"finished","class":{"system":"http://terminology.hl7.org/CodeSystem/v3-ActCode","code":"AMB"},"subject":{"reference":"Patient/p1"},"participant":[{"individual":{"reference":"Practitioner/d1"}}],"period":{"start":"2026-03-01","end":"2026-03-05"},"length":{"value":4,"system":"http://unitsofmeasure.org","code":"d"}`,
		"Encounter/e2":              `"status":"planned","class":{"code":"IMP"},"subject":{"reference":"Patient/p2"},"period":{"start":"2026-06-01"}`,
		"Condition/c1":              `"subject":{"reference":"Patient/p1"},"encounter":{"reference":"Encounter/e1"},"code":{"coding":[{"system":"http://snomed.info/sct","code":"38341003"},{"system":"http://hl7.org/fhir/sid/icd-10","code":"I10"}]},"onsetAge":{"value":52,"system":"http://unitsofmeasure.org","code":"a"},"recordedDate":"2026-03-02"`,
		"Condition/c2":              `"subject":{"reference":"Patient/p2"},"code":{"text":"x"},"onsetRange":{"low":{"value":10,"system":"http://unitsofmeasure.org","code":"a"},"high":{"value":20,"system":"http://unitsofmeasure.org","code":"a"}}`,
		"Appointment/a1":            `"status":"booked","start":"2026-04-01T09:00:00Z","end":"2026-04-01T09:30:00Z","participant":[{"actor":{"reference":"Patient/p1"},"status":"accepted"},{"actor":{"reference":"Patient/p2"},"status":"declined"},{"actor":{"reference":"Practitioner/d1"},"status":"accepted"}]`,
		"MedicationRequest/m1":      `"status":"active","intent":"order","subject":{"reference":"Patient/p1"},"medicationCodeableConcept":{"coding":[{"system":"http://www.nlm.nih.gov/research/umls/rxnorm","code":"860975"}]},"authoredOn":"2026-03-03"`,
		"MedicationRequest/m2":      `"status":"active","intent":"order","subject":{"reference":"Patient/p1"},"medicationReference":{"reference":"Medication/med1"}`,
		"Medication/med1":           `"code":{"text":"x"}`,
		"RiskAssessment/r1":         `"status":"final","subject":{"reference":"Patient/p1"},"prediction":[{"probabilityDecimal":0.02}]`,
		"Invoice/i1":                `"status":"issued","totalNet":{"value":48,"currency":"NPR"}`,
		"Questionnaire/q1":          `"status":"active","url":"http://example.org/q","version":"2"`,
		"QuestionnaireResponse/qr1": `"status":"completed","questionnaire":"http://example.org/q|2","subject":{"reference":"Patient/p1"}`,
		// Two contexts, characteristics and so on, so that values from different ones could be mixed up.
		"Questionnaire/q2":     `"status":"active","useContext":[{"code":{"code":"age"},"valueRange":{"low":{"value":10,"system":"http://unitsofmeasure.org","code":"a"},"high":{"value":20,"system":"http://unitsofmeasure.org","code":"a"}}},{"code":{"code":"venue"},"valueCodeableConcept":{"coding":[{"code":"home"}]}},{"code":{"code":"focus"},"valueCodeableConcept":{"coding":[{"code":"asthma"}]}}]`,
		"Group/g1":             `"type":"person","actual":false,"characteristic":[{"code":{"coding":[{"code":"gender"}]},"valueCodeableConcept":{"coding":[{"code":"female"}]},"exclude":false},{"code":{"coding":[{"code":"smoker"}]},"valueBoolean":true,"exclude":false}]`,
		"DocumentReference/d1": `"status":"current","content":[{"attachment":{"title":"x"}}],"relatesTo":[{"code":"replaces","target":{"reference":"DocumentReference/old"}},{"code":"signs","target":{"reference":"DocumentReference/other"}}]`,
		"MolecularSequence/s1": `"coordinateSystem":0,"referenceSeq":{"genomeBuild":"GRCh37","chromosome":{"coding":[{"code":"7"}]},"windowStart":100,"windowEnd":200},"variant":[{"start":110,"end":120},{"start":150,"end":160}]`,
		"Observation/o1":       `"status":"final","code":{"coding":[{"code":"bp"},{"code":"local"}]},"effectiveDateTime":"2026-01-01","component":[{"code":{"coding":[{"code":"sys"}]},"valueQuantity":{"value":150,"system":"http://unitsofmeasure.org","code":"mm"}},{"code":{"coding":[{"code":"dia"}]},"valueQuantity":{"value":80,"system":"http://unitsofmeasure.org","code":"mm"}},{"code":{"coding":[{"code":"pos"}]},"valueCodeableConcept":{"coding":[{"code":"sitting"}]}}],"subject":{"reference":"Patient/p1"}`,
		"Observation/o2":       `"status":"final","code":{"coding":[{"code":"note"},{"code":"local"}]},"valueString":"All $ fine, thanks"`,
	} {
		typ, id, _ := strings.Cut(path, "/")
		want := 201
		if typ == "Patient" {
			want = 200 // made above, because a patient must exist before anything refers to it
		}
		w.want(w.do("PUT", "/aa/fhir/"+path, `{"resourceType":"`+typ+`","id":"`+id+`",`+fields+`}`), want)
	}
	for query, want := range map[string]string{
		"Encounter?patient=p1":                                                             "e1",
		"Encounter?subject=Patient/p2":                                                     "e2",
		"Encounter?status=finished":                                                        "e1",
		"Encounter?status=http://hl7.org/fhir/encounter-status|finished":                   "e1",
		"Encounter?status=http://example.org|finished":                                     "",
		"Encounter?class=AMB":                                                              "e1",
		"Encounter?date=2026-03-03":                                                        "", // the period is longer than that day
		"Encounter?date=ge2026-03-04":                                                      "e2 e1",
		"Encounter?date=lt2026-04":                                                         "e1",
		"Encounter?_sort=date":                                                             "e1 e2",
		"Encounter?practitioner=d1":                                                        "e1",
		"Encounter?participant=Practitioner/d1":                                            "e1",
		"Encounter?length=gt3":                                                             "e1",
		"Encounter?length=gt3||d":                                                          "e1",
		"Encounter?length=gt5":                                                             "",
		"Condition?code=I10":                                                               "c1",
		"Condition?code=38341003&patient=p1":                                               "c1",
		"Condition?encounter=e1":                                                           "c1",
		"Condition?onset-age=gt50":                                                         "c1",
		"Condition?onset-age=lt25":                                                         "c2",
		"Condition?recorded-date=2026-03-02":                                               "c1",
		"Condition?recorded-date:missing=true":                                             "c2",
		"Appointment?patient=p1":                                                           "a1",
		"Appointment?patient=p2":                                                           "a1",
		"Appointment?practitioner=d1":                                                      "a1",
		"Appointment?location=d1":                                                          "",
		"Appointment?date=2026-04-01":                                                      "a1",
		"MedicationRequest?code=860975":                                                    "m1",
		"MedicationRequest?medication=Medication/med1":                                     "m2",
		"MedicationRequest?patient=p1&_sort=-authoredon":                                   "m1 m2",
		"RiskAssessment?probability=0.02":                                                  "r1",
		"RiskAssessment?probability=lt0.01":                                                "",
		"Invoice?totalnet=gt40":                                                            "i1",
		"Invoice?totalnet=48|urn:iso:std:iso:4217|NPR":                                     "i1",
		"Invoice?totalnet=48|urn:iso:std:iso:4217|USD":                                     "",
		"Organization?name=city":                                                           "org1",
		"Patient?organization=org1":                                                        "p1",
		"QuestionnaireResponse?questionnaire=http://example.org/q":                         "qr1",
		"Questionnaire?context-type-value=venue$home":                                      "q2",
		"Questionnaire?context-type-value=venue$asthma":                                    "",
		"Questionnaire?context-type-value=venue$asthma,focus$asthma":                       "q2",
		"Questionnaire?context-type-quantity=age$gt15":                                     "q2",
		"Questionnaire?context-type-quantity=venue$gt15":                                   "",
		"Group?characteristic-value=gender$female":                                         "g1",
		"Group?characteristic-value=smoker$true":                                           "g1",
		"Group?characteristic-value=smoker$female":                                         "",
		"DocumentReference?relationship=DocumentReference/old$replaces":                    "d1",
		"DocumentReference?relationship=DocumentReference/old$signs":                       "",
		"MolecularSequence?chromosome-variant-coordinate=7$gt140$lt170":                    "s1",
		"MolecularSequence?chromosome-variant-coordinate=7$gt140$lt130":                    "", // one start and another end
		"MolecularSequence?chromosome-variant-coordinate=8$gt140$lt170":                    "",
		"MolecularSequence?chromosome-window-coordinate=7$ge100$le200":                     "s1",
		"Observation?component-code-value-quantity=sys$gt140":                              "o1",
		"Observation?component-code-value-quantity=dia$gt140":                              "",
		"Observation?component-code-value-quantity=|sys$gt140||mm":                         "o1",
		"Observation?component-code-value-concept=pos$sitting":                             "o1",
		"Observation?component-code-value-concept=sys$sitting":                             "",
		"Observation?combo-code-value-concept=pos$sitting":                                 "o1",
		`Observation?code-value-string=note$all \$ fine\, th`:                              "o2",
		"Observation?code-value-string=local$all":                                          "o2",
		"Observation?code-value-string=bp$all":                                             "",
		"Patient?_has:Observation:patient:component-code-value-quantity=sys$gt140":         "p1",
		"Patient?_has:Observation:patient:component-code-value-quantity=dia$gt140":         "",
		"QuestionnaireResponse?questionnaire=" + url.QueryEscape("http://example.org/q|2"): "qr1",
		"QuestionnaireResponse?questionnaire=" + url.QueryEscape("http://example.org/q|3"): "",
	} {
		path := "/aa/fhir/" + strings.NewReplacer("|", "%7C", " ", "%20", `\`, "%5C").Replace(query)
		for _, store.MaxLinked = range []int{normal, 0} { // look up linked records first, or check each result
			ids, _ := w.searchAll(path)
			if got := strings.Join(ids, " "); got != want {
				t.Errorf("%s found %q, want %q", query, got, want)
			}
		}
	}
	for query, want := range map[string]string{
		"Encounter?_id=e1&_include=Encounter:patient":                                             "Patient/p1",
		"Encounter?_id=e1&_include=Encounter:participant":                                         "Practitioner/d1",
		"Encounter?_id=e1&_include=Encounter:participant:Practitioner&_include=Encounter:subject": "Patient/p1 Practitioner/d1",
		"Encounter?_id=e1&_include=Encounter:subject:Group":                                       "",
		"Appointment?_include=Appointment:actor":                                                  "Patient/p1 Patient/p2 Practitioner/d1",
		"Appointment?_include=Appointment:patient":                                                "Patient/p1 Patient/p2",
		"MedicationRequest?_id=m2&_include=MedicationRequest:medication":                          "Medication/med1",
		"Patient?_id=p1&_include=Patient:organization":                                            "Organization/org1",
		"Patient?_id=p1&_revinclude=Encounter:patient&_revinclude=Condition:subject":              "Condition/c1 Encounter/e1",
		"Patient?_id=p2&_revinclude=Appointment:patient":                                          "Appointment/a1",
		"Patient?_id=p2&_include=Patient:link":                                                    "Patient/p1",
		"Patient?_include=Patient:link":                                                           "", // p1 is a match already
		"Practitioner?_revinclude=Encounter:practitioner":                                         "Encounter/e1",
	} {
		var got []string
		entries, _ := w.want(w.do("GET", "/aa/fhir/"+query, ""), 200).json(t)["entry"].([]any)
		for _, e := range entries {
			e := e.(map[string]any)
			if e["search"].(map[string]any)["mode"] == "include" {
				r := e["resource"].(map[string]any)
				got = append(got, r["resourceType"].(string)+"/"+r["id"].(string))
			}
		}
		slices.Sort(got)
		if got := strings.Join(got, " "); got != want {
			t.Errorf("%s included %q, want %q", query, got, want)
		}
	}
	for _, query := range []string{
		"Encounter?_include=Encounter:status", "Encounter?_include=Condition:subject", "Encounter?_include=Encounter",
		"Encounter?_include=Encounter:participant:Patient", "Practitioner?_revinclude=Encounter:patient",
		"Organization?_sort=date", "Encounter?_include=*",
		"Observation?code-value-quantity=x", "Observation?code-value-quantity=x$1$2", "Observation?code-value-quantity=x$", "Observation?code-value-quantity=x$high",
		"Observation?code-value-quantity:missing=true",
	} {
		w.want(w.do("GET", "/aa/fhir/"+query, ""), 400)
	}
	// A link that could show other types needs permission for each.
	w.token = w.tokenWith(map[string]any{"scope": "user/Encounter.s user/Patient.s"})
	w.want(w.do("GET", "/aa/fhir/Encounter?_include=Encounter:patient", ""), 200)
	w.want(w.do("GET", "/aa/fhir/Encounter?_include=Encounter:subject:Patient", ""), 200)
	w.want(w.do("GET", "/aa/fhir/Encounter?_include=Encounter:subject", ""), 403)
	w.want(w.do("GET", "/aa/fhir/Encounter?_include=Encounter:participant", ""), 403)
}

// A search must return exactly what was stored, whatever is in the text.
func TestSearchReturnsTextUnchanged(t *testing.T) {
	w := start(t)
	odd := `"quotes" 'single' back\slash two\\ \n \101 \x41 $1 %s 😀 नेपाल` + "\nnew line\ttab"
	text, err := json.Marshal(odd)
	if err != nil {
		t.Fatal(err)
	}
	w.want(w.do("PUT", "/aa/fhir/Patient/p", `{"resourceType":"Patient","id":"p","name":[{"text":`+string(text)+`}]}`), 201)
	w.want(w.do("PUT", "/aa/fhir/Observation/o", `{"resourceType":"Observation","id":"o","status":"final","subject":{"reference":"Patient/p"},
		"effectiveDateTime":"2026-01-01","code":{"text":`+string(text)+`,"coding":[{"code":"a"},{"code":"b"}]}}`), 201)
	patient := w.want(w.do("GET", "/aa/fhir/Patient/p", ""), 200).json(t)
	observation := w.want(w.do("GET", "/aa/fhir/Observation/o", ""), 200).json(t)
	if got := observation["code"].(map[string]any)["text"]; got != odd {
		t.Fatalf("read %q, want %q", got, odd)
	}
	// Each of these reads the resource with different SQL.
	for query, want := range map[string][]any{
		"Observation?_id=o":                               {observation},
		"Observation?code=a":                              {observation},
		"Observation?code=b":                              {observation},
		"Observation?code=a,b":                            {observation},
		"Observation?_sort=_lastUpdated":                  {observation},
		"Observation?code=a&_include=Observation:patient": {observation, patient},
		"Patient?_revinclude=Observation:patient":         {patient, observation},
	} {
		var got []any
		for _, e := range w.want(w.do("GET", "/aa/fhir/"+query, ""), 200).json(t)["entry"].([]any) {
			got = append(got, e.(map[string]any)["resource"])
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s returned\n%v, want\n%v", query, got, want)
		}
	}
}

var mentioned = regexp.MustCompile(`"reference"\s*:\s*"Patient/([A-Za-z0-9.-]{1,64})["/]`)

// TestSearchOfficialExamples stores HL7's examples, then looks for each by every value it has.
// It takes some minutes, so it only runs when OPENFMR_FHIR_EXAMPLES is set; see internal/fhir/examples_test.go.
func TestSearchOfficialExamples(t *testing.T) {
	name := os.Getenv("OPENFMR_FHIR_EXAMPLES")
	if name == "" {
		t.Skip("needs OPENFMR_FHIR_EXAMPLES")
	}
	z, err := zip.OpenReader(name)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	w := start(t)
	patients := map[string]bool{}
	stored, refused, searches := 0, 0, 0
	used := map[string]bool{}
	tried := map[string]int{}
	for _, f := range z.File {
		if !strings.HasSuffix(f.Name, ".json") {
			continue
		}
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		b = []byte(strings.TrimPrefix(string(b), "\uFEFF"))
		o, err := fhir.Parse(b)
		if err != nil {
			continue
		}
		typ, _ := o["resourceType"].(string)
		id, _ := o["id"].(string)
		if !fhir.IsType(typ) || id == "" || len(fhir.Validate(typ, o)) > 0 {
			continue
		}
		base := w.url + "/aa/fhir"
		v, issues := search.Extract(typ, o, base, time.UTC)
		if len(issues) > 0 {
			t.Errorf("%s: %v", f.Name, issues)
			continue
		}
		for _, m := range mentioned.FindAllStringSubmatch(string(b), -1) {
			if p := m[1]; !patients[p] && !(typ == "Patient" && p == id) {
				w.do("PUT", "/aa/fhir/Patient/"+p, `{"resourceType":"Patient","id":"`+p+`"}`)
				patients[p] = true
			}
		}
		if typ == "Patient" {
			patients[id] = true
		}
		if a := w.do("PUT", "/aa/fhir/"+typ+"/"+id, string(b)); a.StatusCode >= 300 {
			refused++
			t.Logf("%s refused: %.300s", f.Name, a.body)
			continue
		}
		stored++
		check := func(param, value string) {
			if len([]rune(value)) > search.MaxText || value == "library-fhir-helpers-predecessor" {
				return // longer than the server allows, and an example that is not a web address
			}
			key := typ + "." + param
			used[key] = true
			if tried[key]++; tried[key] > 5 {
				return
			}
			searches++
			q := url.Values{"_id": {id}, param: {value}}
			a := w.do("GET", "/aa/fhir/"+typ+"?"+q.Encode(), "")
			if a.StatusCode != http.StatusOK {
				t.Errorf("%s: %s=%s: status %d %.300s", f.Name, param, value, a.StatusCode, a.body)
			} else if entries, _ := a.json(t)["entry"].([]any); len(entries) != 1 {
				t.Errorf("%s: %s=%s did not find it", f.Name, param, value)
			}
		}
		escape := strings.NewReplacer(`\`, `\\`, `,`, `\,`, `|`, `\|`, `$`, `\$`).Replace
		for _, x := range v.Tokens {
			check(x.Param, escape(x.System)+"|"+escape(x.Code))
		}
		for _, x := range v.Strings {
			check(x.Param, escape(x.Exact))
		}
		for _, x := range v.Dates {
			check(x.Param, "ge"+x.Low.UTC().Format("2006-01-02T15:04:05Z"))
		}
		for _, x := range v.Quantities {
			if x.Low != nil {
				check(x.Param, "ge"+x.Low.String())
			}
		}
		for _, x := range v.URIs {
			check(x.Param, escape(x.URI))
		}
		for _, x := range v.References {
			if x.URL != "" {
				check(x.Param, escape(x.URL))
			} else {
				check(x.Param, x.Type+"/"+x.ID)
			}
		}
		if v.Patient != "" {
			for _, p := range search.Params(typ) {
				if p.Promoted == search.PatientColumn {
					check(p.Code, "Patient/"+v.Patient)
				}
			}
		}
		for _, p := range search.Params(typ) {
			if p.Promoted == search.CodeColumn {
				for _, x := range v.Codes {
					check(p.Code, escape(x.System)+"|"+escape(x.Code))
				}
			}
			if p.Promoted == search.DateColumn && v.When != nil {
				check(p.Code, "ge"+v.When.Low.UTC().Format("2006-01-02T15:04:05Z"))
			}
		}
	}
	total := 0
	for _, typ := range fhir.Types {
		total += len(search.Params(typ))
	}
	fmt.Printf("%d stored, %d refused, %d searches, %d of %d parameters used\n", stored, refused, searches, len(used), total)
}
