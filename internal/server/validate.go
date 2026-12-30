package server

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/store"
)

// $validate checks a resource without saving it. The answer is 200 whether or not the resource
// is valid; any other status means that it could not be checked.
// See https://hl7.org/fhir/R4/resource-operation-validate.html

// validation is what a $validate request asks for, and what was found before the profiles are checked.
type validation struct {
	resource fhir.Object
	profiles []string // that the caller named
	problems []fhir.Issue
	sound    fhir.Object // the resource without what is wrong in it, for the profiles; nil if that can't be

	body    []byte
	isXML   bool
	from    string // where the resource is in the body
	strange string // what an extension is that no package defines: "error", "warning", or "" for the default
}

// readValidate reads the resource and checks it against FHIR itself, before a transaction starts.
func readValidate(r *request) error {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return badRequest("invalid", "the parameters could not be read")
	}
	v := &r.validation
	for name, values := range query {
		for _, value := range values {
			if name == "_format" {
				continue
			}
			if err := v.option(r.action.typ, name, value); err != nil {
				return err
			}
		}
	}
	if v.body, err = readBody(r); err != nil {
		return err
	}
	v.isXML = r.isXML()
	resource, unread, err := r.parse(v.body)
	if err != nil {
		return err
	}
	v.resource = resource
	v.from = r.action.typ
	if v.resource["resourceType"] == "Parameters" {
		if err := v.parameters(r.action.typ, v.resource); err != nil {
			return err
		}
	}
	_, v.problems = check(r, v.resource)
	for i := range unread { // what is wrong with the XML itself
		rest, inside := strings.CutPrefix(unread[i].Path, v.from)
		if !inside {
			return &problem{http.StatusBadRequest, "structure", "the parameters are not valid", unread}
		}
		unread[i].Path = r.action.typ + rest
	}
	v.problems = append(unread, slices.DeleteFunc(v.problems, func(p fhir.Issue) bool {
		return slices.ContainsFunc(unread, func(u fhir.Issue) bool { return u.Path == p.Path })
	})...)
	v.sound, _ = fhir.Sound(v.resource, v.problems)
	return nil
}

func (s *Server) validate(r *request, tx *store.Tx) (*response, error) {
	v := &r.validation
	list, broken := []reported{}, false
	for _, p := range v.problems {
		severity, code := "error", "invalid"
		if p.Local { // the resource is valid, but saving it here would fail
			severity, code = "warning", "business-rule"
		}
		broken = broken || !p.Local
		list = append(list, reported{severity, code, p})
	}
	loaded, err := tx.HasCodes(r.Context())
	if err != nil {
		return nil, err
	}
	unfinished := false
	note := "checked against the base FHIR R4 (4.0.1) definitions"
	switch profiles := append(fhir.Claims(v.resource), v.profiles...); {
	case len(profiles) == 0 && (r.terms == nil && !loaded && v.strange != "error" && !fhir.HasModifiers(v.resource) || v.sound == nil):
		note += "; the resource names no profile, so none was checked"
	case v.sound == nil: // a profile builds on FHIR, so its answers would mislead
		unfinished = true
	default:
		found, err := s.profiles(r, tx, v)
		if err != nil {
			return nil, err
		}
		list = append(list, found...)
		slices.SortStableFunc(list, func(a, b reported) int { return cmp.Compare(a.severity, b.severity) }) // error, warning
		if len(profiles) > 0 {
			note += " and the profiles that are named"
		} else {
			note += "; the resource names no profile, so none was checked"
		}
	}
	tooMany := len(list) >= fhir.MaxIssues
	if tooMany {
		list = list[:fhir.MaxIssues]
	}
	issues := v.issues(list)
	if unfinished {
		issues = append(issues, finding("warning", "incomplete", "profiles are checked after these problems are corrected"))
	}
	if tooMany {
		issues = append(issues, finding("warning", "incomplete",
			fmt.Sprintf("only the first %d problems are listed; correct them and check again", fhir.MaxIssues)))
	}
	if r.terms != nil && v.sound != nil {
		note += "; the terminology server was asked about codes that are not in FHIR or in the packages in use"
	} else {
		note += "; codes from lists that are not in FHIR or in the packages in use"
		if !loaded {
			note += ", such as SNOMED CT, LOINC and ICD,"
		}
		note += " were not checked"
	}
	issues = append(issues, finding("information", "informational", note))
	body, err := fhir.Marshal(fhir.Object{"resourceType": "OperationOutcome", "issue": issues})
	return &response{status: http.StatusOK, body: body}, err
}

// reported is a problem and how the answer calls it.
type reported struct {
	severity, code string // from FHIR's lists
	fhir.Issue
}

// issues writes problems for the answer, with where they are in the text that was sent.
func (v *validation) issues(list []reported) []any {
	var paths []string
	for _, p := range list {
		paths = append(paths, p.Path)
	}
	var places map[string]fhir.Position
	if len(paths) > 0 {
		places = fhir.Positions(v.body, v.isXML, v.from, paths)
	}
	issues := []any{}
	for _, p := range list {
		one := finding(p.severity, p.code, p.Path+" "+p.Message, p.Path)
		describe(one, p.Issue)
		if at, ok := places[p.Path]; ok {
			one["extension"] = []any{
				fhir.Object{"url": fhir.CoreProfiles + "operationoutcome-issue-line", "valueInteger": at.Line},
				fhir.Object{"url": fhir.CoreProfiles + "operationoutcome-issue-col", "valueInteger": at.Column},
			}
		}
		issues = append(issues, one)
	}
	return issues
}

// profiles checks the resource against profiles from the tenant's packages.
func (s *Server) profiles(r *request, tx *store.Tx, v *validation) (list []reported, err error) {
	library, err := tx.Library(r.Context())
	if err != nil {
		return nil, err
	}
	for _, url := range v.profiles {
		// FHIR requires an error here, because leaving it out would make the resource look valid.
		if p, err := library.Profile(url); err != nil {
			return nil, err
		} else if p == nil {
			return nil, badRequest("not-supported", "this profile is not in the packages that this organisation uses")
		}
	}
	found, err := fhir.CheckProfiles(v.sound, v.profiles, library, r.terms)
	for _, f := range fhir.Unrelated(found, v.problems) {
		severity, code := "error", "invalid"
		switch f.Level {
		case fhir.Advice:
			severity = "warning"
		case fhir.Unchecked:
			if severity, code = "warning", "not-supported"; f.Code == fhir.UnknownExt && (v.strange == "error" || v.strange == "" && f.InModifier()) {
				severity, code = "error", "extension"
			}
		}
		list = append(list, reported{severity, code, f.Issue})
	}
	return list, err
}

// followsProfiles refuses a record that breaks a profile it names, if the tenant wants that.
// What can't be checked is no reason to refuse it.
func followsProfiles(r *request, tx *store.Tx) error {
	if !r.mustFollowProfiles() {
		return nil
	}
	library, err := tx.Library(r.Context())
	if err != nil {
		return err
	}
	found, err := fhir.CheckProfiles(r.document.Object, nil, library, r.terms)
	if err != nil {
		return err
	}
	var issues []fhir.Issue
	for _, f := range found {
		if f.Level == fhir.Broken && len(issues) < fhir.MaxIssues {
			issues = append(issues, f.Issue)
		}
	}
	if len(issues) > 0 {
		return &problem{http.StatusUnprocessableEntity, "invalid", "the resource breaks a profile that it names", issues}
	}
	return nil
}

func (r *request) mustFollowProfiles() bool {
	return r.principal.Tenant.RefuseProfileErrors && len(fhir.Claims(r.document.Object)) > 0
}

// askAboutCodes finds out what the terminology server says about the codes in some requests, which
// are parts of r or r itself. It does so before their transaction, because waiting for another server
// must not hold a database connection. The check in the transaction uses only these answers.
func (s *Server) askAboutCodes(r *request, parts ...*request) error {
	if s.Terminology == nil {
		return nil
	}
	var check []*request
	for _, p := range parts {
		if p.validation.resource != nil || p.document.Object != nil && p.mustFollowProfiles() {
			check = append(check, p)
		}
	}
	if len(check) == 0 {
		return nil
	}
	round := s.Terminology.Round(len(check))
	for _, p := range check {
		p.terms = round
	}
	// An answer can lead to another question, but rarely to a third.
	for range 3 {
		err := s.store.InTenant(r.Context(), r.principal.Tenant, r.principal.Caller(), func(tx *store.Tx) error {
			library, err := tx.Library(r.Context())
			if err != nil {
				return err
			}
			for _, p := range check {
				o, profiles := p.document.Object, []string(nil)
				if p.validation.resource != nil {
					if p.validation.sound == nil {
						continue // CheckProfiles needs a resource without problems
					}
					o, profiles = p.validation.sound, p.validation.profiles
				}
				if _, err := fhir.CheckProfiles(o, profiles, library, round); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if !round.Fetch(r.Context()) {
			break
		}
	}
	return nil
}

// parameters reads the resource inside a Parameters resource, and the options beside it.
func (v *validation) parameters(typ string, o fhir.Object) error {
	var found fhir.Object
	oneResource := badRequest("invalid", "Parameters must hold one resource, in the parameter named resource")
	list, _ := o["parameter"].([]any)
	for i, p := range list {
		p, _ := p.(fhir.Object)
		name, _ := p["name"].(string)
		if name == "resource" {
			resource, ok := p["resource"].(fhir.Object)
			if !ok || found != nil {
				return oneResource
			}
			found, v.from = resource, fmt.Sprintf("Parameters.parameter[%d].resource", i)
			continue
		}
		value := ""
		for _, key := range []string{"valueCode", "valueUri", "valueCanonical", "valueUrl", "valueString"} {
			if s, ok := p[key].(string); ok {
				value = s
			}
		}
		if err := v.option(typ, name, value); err != nil {
			return err
		}
	}
	if found == nil {
		return oneResource
	}
	v.resource = found
	return nil
}

func (v *validation) option(typ, name, value string) error {
	switch name {
	case "profile":
		if !fhir.IsCoreProfile(typ, value) {
			v.profiles = append(v.profiles, value)
		}
		if len(v.profiles) > 10 {
			return badRequest("too-costly", "name at most 10 profiles")
		}
		return nil
	case "unknown-extensions":
		if value != "error" && value != "warning" {
			return badRequest("invalid", "unknown-extensions must be error or warning")
		}
		v.strange = value
		return nil
	case "mode":
		return badRequest("not-supported", "mode is not supported yet; leave it out for a general check")
	}
	return badRequest("not-supported", "$validate only supports the parameters resource, profile and unknown-extensions")
}

func finding(severity, code, text string, paths ...string) fhir.Object {
	o := fhir.Object{"severity": severity, "code": code, "diagnostics": text}
	if len(paths) > 0 {
		o["expression"] = paths
	}
	return o
}

func badRequest(code, message string) *problem {
	return &problem{http.StatusBadRequest, code, message, nil}
}
