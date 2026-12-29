package fhir_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/openfmr/openfmr/internal/fhir"
)

// newLibrary makes a Library from definitions written as JSON.
func newLibrary(definitions ...string) *folder {
	f := &folder{map[string][]byte{}, map[string]*fhir.Profile{}, map[string]*fhir.ValueSet{}, map[string]*fhir.CodeSystem{}}
	for _, d := range definitions {
		o, err := fhir.Parse([]byte(d))
		if err != nil {
			panic(err)
		}
		f.raw[fmt.Sprint(o["resourceType"], " ", o["url"])] = []byte(d)
	}
	return f
}

func structure(url, typ string, elements ...string) string {
	return `{"resourceType":"StructureDefinition","url":"http://x/` + url + `","type":"` + typ + `","snapshot":{"element":[{"path":"` + typ + `"},` + strings.Join(elements, ",") + `]}}`
}

var testLibrary = []string{
	structure("patient", "Patient",
		`{"path":"Patient.extension","min":0,"max":"*","slicing":{"discriminator":[{"type":"value","path":"url"}],"rules":"open"}}`,
		`{"path":"Patient.extension","sliceName":"clan","min":1,"max":"1","type":[{"code":"Extension","profile":["http://x/clan"]}]}`,
		`{"path":"Patient.identifier","min":1,"max":"3","slicing":{"discriminator":[{"type":"value","path":"system"}],"rules":"closed"}}`,
		`{"path":"Patient.identifier","sliceName":"national","min":1,"max":"1","constraint":[{"key":"id-1","severity":"error","human":"ten digits","expression":"value.matches('[0-9]{10}')"}]}`,
		`{"path":"Patient.identifier.system","min":1,"max":"1","fixedUri":"http://x/national"}`,
		`{"path":"Patient.identifier.value","min":1,"max":"1"}`,
		`{"path":"Patient.identifier","sliceName":"card","min":0,"max":"1"}`,
		`{"path":"Patient.identifier.system","min":1,"max":"1","fixedUri":"http://x/card"}`,
		`{"path":"Patient.identifier.value","min":0,"max":"1","maxLength":5}`,
		`{"path":"Patient.name","min":0,"max":"1"}`,
		`{"path":"Patient.name.family","min":1,"max":"1"}`,
		`{"path":"Patient.birthDate","min":0,"max":"1","minValueDate":"1900-01-01","constraint":[{"key":"b-1","severity":"warning","human":"a whole date","expression":"toString().length() = 10"}]}`,
		`{"path":"Patient.photo","min":0,"max":"0"}`,
		`{"path":"Patient.contact","min":0,"max":"*","constraint":[{"key":"c-1","severity":"error","human":"same gender","expression":"gender = %resource.gender"}]}`,
		`{"path":"Patient.maritalStatus","min":0,"max":"1","binding":{"strength":"extensible","valueSet":"http://x/marital"}}`,
		`{"path":"Patient.managingOrganization","min":0,"max":"1","type":[{"code":"Reference","targetProfile":["http://x/organization"]}]}`),
	structure("clan", "Extension", `{"path":"Extension.url","min":1,"max":"1","fixedUri":"http://x/clan"}`,
		`{"path":"Extension.value[x]","min":1,"max":"1","type":[{"code":"Coding"}],"binding":{"strength":"required","valueSet":"http://x/clans"}}`),
	structure("organization", "Organization", `{"path":"Organization.name","min":1,"max":"1"}`),
	structure("observation", "Observation",
		`{"path":"Observation.code","min":1,"max":"1","patternCodeableConcept":{"coding":[{"system":"http://loinc.org","code":"1"}]}}`,
		`{"path":"Observation.value[x]","min":0,"max":"1","type":[{"code":"Quantity"},{"code":"string"}]}`,
		`{"path":"Observation.bodySite","min":0,"max":"1","binding":{"strength":"required","valueSet":"http://x/under"}}`,
		`{"path":"Observation.method","min":0,"max":"1","binding":{"strength":"required","valueSet":"http://x/outside"}}`),
	`{"resourceType":"StructureDefinition","url":"http://x/differential","type":"Patient"}`,
	`{"resourceType":"ValueSet","url":"http://x/clans","compose":{"include":[{"system":"http://x/c","concept":[{"code":"a"},{"code":"b"}]}],"exclude":[{"system":"http://x/c","concept":[{"code":"b"}]}]}}`,
	`{"resourceType":"ValueSet","url":"http://x/marital","compose":{"include":[{"valueSet":["http://x/clans"]},{"valueSet":["http://x/marital"]}]}}`,
	`{"resourceType":"ValueSet","url":"http://x/under","compose":{"include":[{"system":"http://x/tree","filter":[{"property":"concept","op":"descendent-of","value":"top"}]}]}}`,
	`{"resourceType":"ValueSet","url":"http://x/outside","compose":{"include":[{"system":"http://snomed.info/sct"}]}}`,
	`{"resourceType":"CodeSystem","url":"http://x/tree","content":"complete","concept":[{"code":"top","concept":[{"code":"mid","concept":[{"code":"low"}]}]},{"code":"other"}]}`,
}

func TestCheckProfiles(t *testing.T) {
	const clan = `"extension":[{"url":"http://x/clan","valueCoding":{"system":"http://x/c","code":"a"}}]`
	const national = `{"system":"http://x/national","value":"1234567890"}`
	const card = `{"system":"http://x/card","value":"12345"}`
	patient := func(more string) string {
		return `{"resourceType":"Patient",` + clan + `,"identifier":[` + national + `]` + more + `}`
	}
	ids := func(list string) string { return `{"resourceType":"Patient",` + clan + `,"identifier":[` + list + `]}` }
	observation := func(more string) string {
		return `{"resourceType":"Observation","status":"final","code":{"coding":[{"system":"http://y","code":"2"},{"system":"http://loinc.org","code":"1","display":"One"}]}` + more + `}`
	}
	site := func(system, code string) string {
		return observation(`,"bodySite":{"coding":[{"system":"` + system + `","code":"` + code + `"}]}`)
	}
	organization := func(fields string) string {
		return patient(`,"contained":[{"resourceType":"Organization","id":"o",` + fields + `}],"managingOrganization":{"reference":"#o"}`)
	}
	for _, tt := range []struct{ name, profile, resource, want string }{
		{"follows it", "patient", patient(`,"name":[{"family":"A"}],"birthDate":"2000-01-01"`), ""},
		{"no extension", "patient", `{"resourceType":"Patient","identifier":[` + national + `]}`, "broken Patient.extension is required by the profile of the kind clan"},
		{"other extension", "patient", `{"resourceType":"Patient","extension":[{"url":"http://y","valueCode":"a"}],"identifier":[` + national + `]}`, "broken Patient.extension is required by the profile of the kind clan\nunchecked Patient.extension[0] was not checked against http://y"},
		{"wrong type in extension", "patient", strings.Replace(patient(""), `"valueCoding":{"system":"http://x/c","code":"a"}`, `"valueString":"a"`, 1), "broken Patient.extension[0].valueString must have one of the types"},
		{"code not in the list", "patient", strings.Replace(patient(""), `"code":"a"`, `"code":"c"`, 1), "broken Patient.extension[0].valueCoding must have a code from"},
		{"code left out of the list", "patient", strings.Replace(patient(""), `"code":"a"`, `"code":"b"`, 1), "broken Patient.extension[0].valueCoding must have a code from"},
		{"no identifier", "patient", `{"resourceType":"Patient",` + clan + `}`, "broken Patient.identifier is required by the profile\nbroken Patient.identifier is required by the profile of the kind national"},
		{"two kinds", "patient", ids(national + "," + card), ""},
		{"kind missing", "patient", ids(card), "broken Patient.identifier is required by the profile of the kind national"},
		{"kind twice", "patient", ids(national + "," + national), "broken Patient.identifier must have at most 1 values of the kind national"},
		{"unknown kind", "patient", ids(national + `,{"system":"http://y"}`), "broken Patient.identifier[1] is not one of the kinds"},
		{"rule of a kind", "patient", ids(`{"system":"http://x/national","value":"12"}`), "broken Patient.identifier[0] breaks the rule: ten digits (id-1)"},
		{"too long", "patient", ids(national + `,{"system":"http://x/card","value":"123456"}`), "broken Patient.identifier[1].value must have at most 5"},
		{"too many", "patient", patient(`,"name":[{"family":"A"},{"family":"B"}]`), "broken Patient.name must have at most 1"},
		{"missing inside", "patient", patient(`,"name":[{"text":"A"}]`), "broken Patient.name[0].family is required"},
		{"not allowed", "patient", patient(`,"photo":[{"title":"x"}]`), "broken Patient.photo is not allowed"},
		{"too early", "patient", patient(`,"birthDate":"1850-01-01"`), "broken Patient.birthDate is outside the range"},
		{"only advice", "patient", patient(`,"birthDate":"2000"`), "advice Patient.birthDate breaks the rule: a whole date (b-1)"},
		{"code that need not fit", "patient", patient(`,"maritalStatus":{"coding":[{"system":"http://x/c","code":"zz"}]}`), "unchecked Patient.maritalStatus"},
		{"rule that can't be decided", "patient", patient(`,"contact":[{"name":{"family":"A"}}]`), "unchecked Patient.contact[0] could not be checked for this rule"},
		{"text instead of a code", "patient", patient(`,"maritalStatus":{"text":"x"}`), ""},
		{"reference that fits", "patient", organization(`"name":"O"`), ""},
		{"reference that does not", "patient", organization(`"identifier":[{"value":"1"}]`), "broken Patient.managingOrganization must refer to one of"},
		{"reference outside", "patient", patient(`,"managingOrganization":{"reference":"Organization/1"}`), ""},
		{"pattern among others", "observation", observation(""), ""},
		{"no pattern", "observation", `{"resourceType":"Observation","status":"final","code":{"text":"x"}}`, "broken Observation.code must have the value"},
		{"allowed type", "observation", observation(`,"valueString":"x"`), ""},
		{"other type", "observation", observation(`,"valueBoolean":true`), "broken Observation.valueBoolean must have one of the types"},
		{"code below", "observation", site("http://x/tree", "low"), ""},
		{"the top itself", "observation", site("http://x/tree", "top"), "broken Observation.bodySite must have a code"},
		{"code beside", "observation", site("http://x/tree", "other"), "broken Observation.bodySite must have a code"},
		{"other system", "observation", site("http://y", "low"), "broken Observation.bodySite must have a code"},
		{"list outside", "observation", observation(`,"method":{"coding":[{"system":"http://snomed.info/sct","code":"1"}]}`), "unchecked Observation.method has a code that could not be checked"},
		{"certainly not in the list outside", "observation", observation(`,"method":{"coding":[{"system":"http://y","code":"1"}]}`), "broken Observation.method must have a code"},
		{"code that does not exist", "patient", patient(`,"maritalStatus":{"text":"x"},"generalPractitioner":[{"identifier":{"type":{"coding":[{"system":"http://x/tree","code":"zz"}]}}}]`), "broken Patient.generalPractitioner[0].identifier.type.coding[0] has a code that does not exist"},
		{"code of another version", "patient", patient(`,"communication":[{"language":{"coding":[{"system":"http://x/tree","code":"zz","version":"9"}]}}]`), ""},
		{"extension that no profile mentions", "", `{"resourceType":"Patient","name":[{"family":"A","_family":{"extension":[{"url":"http://x/clan","valueString":"a"}]}}]}`, "broken Patient.name[0].family.extension[0].valueString must have one of the types"},
		{"unknown extension", "", `{"resourceType":"Patient","extension":[{"url":"http://y","valueCode":"a"}]}`, "unchecked Patient.extension[0] was not checked against http://y"},
		{"unknown profile", "none", patient(""), "unchecked Patient was not checked against http://x/none"},
		{"no snapshot", "differential", patient(""), "unchecked Patient was not checked against http://x/differential: it was published without"},
		{"profile for another type", "observation", patient(""), "broken Patient must be a Observation"},
		{"named by the resource", "", patient(`,"meta":{"profile":["http://x/observation"]}`), "broken Patient must be a Observation"},
		{"inside a Bundle", "", `{"resourceType":"Bundle","type":"collection","entry":[{"fullUrl":"urn:uuid:3f0c3b8e-0000-4000-8000-000000000001","resource":` + patient(`,"meta":{"profile":["http://x/patient"]},"photo":[{"title":"x"}]`) + `}]}`, "broken Bundle.entry[0].resource.photo is not allowed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o, err := fhir.Parse([]byte(tt.resource))
			if err != nil {
				t.Fatal(err)
			}
			if issues := fhir.Validate(o["resourceType"].(string), o); len(issues) > 0 {
				t.Fatalf("the test resource is not valid: %v", issues)
			}
			var urls []string
			if tt.profile != "" {
				urls = []string{"http://x/" + tt.profile}
			}
			found, err := fhir.CheckProfiles(o, urls, newLibrary(testLibrary...), nil)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, f := range found {
				got += fmt.Sprintln([]string{"broken", "advice", "unchecked"}[f.Level], f.Path, f.Message)
			}
			if !strings.HasPrefix(got, tt.want) || tt.want == "" && got != "" || strings.Count(got, "\n") > strings.Count(tt.want, "\n")+1 {
				t.Errorf("got %q, want only %q", got, tt.want)
			}
		})
	}
}
