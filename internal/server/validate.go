package server

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/store"
)

// $validate checks a resource without saving it. The answer is 200 whether or not the resource
// is valid; any other status means that it could not be checked.
// See https://hl7.org/fhir/R4/resource-operation-validate.html

const baseProfiles = "http://hl7.org/fhir/StructureDefinition/"

// readValidate reads and checks the resource, before a transaction starts.
func readValidate(r *request) error {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return badRequest("invalid", "the parameters could not be read")
	}
	for name, values := range query {
		for _, value := range values {
			if name == "_format" {
				continue
			}
			if err := checkOption(r.action.typ, name, value); err != nil {
				return err
			}
		}
	}
	o, err := readObject(r)
	if err != nil {
		return err
	}
	if o["resourceType"] == "Parameters" {
		if o, err = fromParameters(r.action.typ, o); err != nil {
			return err
		}
	}
	_, problems := check(r, o)
	r.findings = findings(r.action.typ, o, problems)
	return nil
}

func (s *Server) validate(r *request, _ *store.Tx) (*response, error) {
	body, err := fhir.Marshal(fhir.Object{"resourceType": "OperationOutcome", "issue": r.findings})
	return &response{status: http.StatusOK, body: body}, err
}

// fromParameters returns the resource inside a Parameters resource, and checks the options beside it.
func fromParameters(typ string, o fhir.Object) (found fhir.Object, err error) {
	oneResource := badRequest("invalid", "Parameters must hold one resource, in the parameter named resource")
	list, _ := o["parameter"].([]any)
	for _, p := range list {
		p, _ := p.(fhir.Object)
		name, _ := p["name"].(string)
		if name == "resource" {
			resource, ok := p["resource"].(fhir.Object)
			if !ok || found != nil {
				return nil, oneResource
			}
			found = resource
			continue
		}
		value := ""
		for _, key := range []string{"valueCode", "valueUri", "valueCanonical", "valueUrl", "valueString"} {
			if s, ok := p[key].(string); ok {
				value = s
			}
		}
		if err := checkOption(typ, name, value); err != nil {
			return nil, err
		}
	}
	if found == nil {
		return nil, oneResource
	}
	return found, nil
}

// checkOption refuses what the server can't do yet. FHIR requires an error for a profile that
// can't be checked, because leaving it out would make the resource look valid.
func checkOption(typ, name, value string) error {
	switch name {
	case "profile":
		if isBaseProfile(typ, value) {
			return nil
		}
		return badRequest("not-supported", "the server can't check this profile yet, only the base FHIR R4 definition of "+typ)
	case "mode":
		return badRequest("not-supported", "mode is not supported yet; leave it out for a general check")
	}
	return badRequest("not-supported", "$validate only supports the parameters resource and profile")
}

func isBaseProfile(typ, url string) bool {
	url, version, versioned := strings.Cut(url, "|")
	return url == baseProfiles+typ && (!versioned || version == "4.0.1")
}

// findings lists the problems, and always says what was not checked.
func findings(typ string, o fhir.Object, problems []fhir.Issue) []any {
	list := []any{}
	for _, p := range problems {
		severity, code := "error", "invalid"
		if p.Local { // the resource is valid, but saving it here would fail
			severity, code = "warning", "business-rule"
		}
		list = append(list, finding(severity, code, p.Path+" "+p.Message, p.Path))
	}
	if len(problems) >= fhir.MaxIssues {
		list = append(list, finding("warning", "incomplete",
			fmt.Sprintf("only the first %d problems are listed; correct them and check again", fhir.MaxIssues)))
	}
	if claims := otherProfiles(typ, o); len(claims) > 0 {
		list = append(list, finding("warning", "not-supported",
			"the resource names a profile that was not checked", claims[:min(len(claims), fhir.MaxIssues)]...))
	}
	return append(list, finding("information", "informational",
		"checked against the base FHIR R4 (4.0.1) definitions; profiles, and codes from systems outside FHIR such as SNOMED CT, LOINC and ICD, were not checked"))
}

func finding(severity, code, text string, paths ...string) fhir.Object {
	o := fhir.Object{"severity": severity, "code": code, "diagnostics": text}
	if len(paths) > 0 {
		o["expression"] = paths
	}
	return o
}

// otherProfiles returns where a resource, or one inside it, says that it follows a profile.
func otherProfiles(path string, o fhir.Object) (paths []string) {
	typ, _ := o["resourceType"].(string)
	meta, _ := o["meta"].(fhir.Object)
	list, _ := meta["profile"].([]any)
	for i, p := range list {
		if p, ok := p.(string); ok && !isBaseProfile(typ, p) {
			paths = append(paths, fmt.Sprintf("%s.meta.profile[%d]", path, i))
		}
	}
	contained, _ := o["contained"].([]any)
	for i, c := range contained {
		c, _ := c.(fhir.Object)
		paths = append(paths, otherProfiles(fmt.Sprintf("%s.contained[%d]", path, i), c)...)
	}
	entries, _ := o["entry"].([]any)
	for i, e := range entries {
		e, _ := e.(fhir.Object)
		resource, _ := e["resource"].(fhir.Object)
		paths = append(paths, otherProfiles(fmt.Sprintf("%s.entry[%d].resource", path, i), resource)...)
	}
	return paths
}

func badRequest(code, message string) *problem {
	return &problem{http.StatusBadRequest, code, message, nil}
}
