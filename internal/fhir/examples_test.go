package fhir

import (
	"archive/zip"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
)

// faulty are the examples that break FHIR's own rules, for example by leaving out a required
// element. HL7's generated files named *questionnaire.json lack the required linkId too.
// observation-decimal.json is correct, but has larger numbers than this server accepts.
var faulty = strings.Fields(`
	codesystem-extensions-CodeSystem-author.json codesystem-extensions-CodeSystem-effective.json
	codesystem-extensions-CodeSystem-end.json codesystem-extensions-CodeSystem-keyword.json
	codesystem-extensions-CodeSystem-workflow.json
	dataelements.json definition.json devicemetric-example.json
	deviceusestatement-example.json event.json fivews.json medicationrequest0301.json observation-decimal.json
	observation-example-clinical-gender.json package-min-ver.json
	questionnaireresponse-extensions-QuestionnaireResponse-item-subject.json request.json
	valueset-extensions-ValueSet-author.json valueset-extensions-ValueSet-effective.json
	valueset-extensions-ValueSet-end.json valueset-extensions-ValueSet-keyword.json
	valueset-extensions-ValueSet-workflow.json`)

// TestOfficialExamples checks the examples that HL7 publishes with FHIR. They are 200 MB, so
// this only runs when OPENFMR_FHIR_EXAMPLES names the file https://hl7.org/fhir/R4/examples-json.zip.
func TestOfficialExamples(t *testing.T) {
	name := os.Getenv("OPENFMR_FHIR_EXAMPLES")
	if name == "" {
		t.Skip("needs OPENFMR_FHIR_EXAMPLES")
	}
	z, err := zip.OpenReader(name)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	checked, skipped := 0, 0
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
		name := path.Base(f.Name)
		known := slices.Contains(faulty, name) || strings.HasSuffix(name, "questionnaire.json")
		o, err := Parse([]byte(strings.TrimPrefix(string(b), "\uFEFF")))
		if err != nil {
			if !known {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		typ, _ := o["resourceType"].(string)
		checked++
		issues := Validate(typ, o)
		if known {
			skipped++
			continue
		}
		for _, issue := range issues {
			t.Errorf("%s: %s %s", name, issue.Path, issue.Message)
		}
	}
	t.Logf("checked %d examples; %d have known faults", checked, skipped)
}
