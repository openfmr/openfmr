// Package search knows the FHIR search parameters: how to read their values from
// a resource, and how to understand a search request. It does not talk to the database.
package search

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"

	"github.com/openfmr/openfmr/internal/fhir"
)

// Kind is a FHIR search parameter type.
type Kind string

// The kinds the server supports.
const (
	Token     Kind = "token"
	String    Kind = "string"
	Date      Kind = "date"
	Numeric   Kind = "number"
	Quantity  Kind = "quantity"
	Reference Kind = "reference"
	URI       Kind = "uri"
	Composite Kind = "composite" // several values joined with $
)

// Promoted names a set of columns in the resource table that hold a parameter's values.
// See "Search" in docs/design/0001-storage-and-tenancy.md.
type Promoted string

// The promoted columns.
const (
	PatientColumn Promoted = "patient"
	CodeColumn    Promoted = "code"
	DateColumn    Promoted = "date"
	ValueColumn   Promoted = "value"
)

// Param is one search parameter of one resource type.
type Param struct {
	Type     string // the resource type
	Code     string // the name used in the address
	Kind     Kind
	Promoted Promoted // empty for most parameters
	Expands  []string // this parameter means any of these others, and stores nothing itself
	Targets  []string // the resource types a reference may point to; empty means any

	// ID is set for a parameter from a package, which only some tenants have. NotReady means that
	// older records are not indexed by it yet, so a search would miss them.
	ID       int
	NotReady bool

	// Links says that a reference names a record by its type and id, so that it can be
	// followed. The others give the web address of a definition, such as a questionnaire.
	Links bool

	// Parts are the parameters that a composite joins. One of the lists must match completely.
	// A composite stores nothing itself.
	Parts [][]*Param

	// Element is set when a composite needs this parameter's values to come from the same
	// repeated element, such as "component". The values are then stored with its number.
	Element string

	expression *fhir.Expression
	fold       bool // ignore upper and lower case in a token
	deceased   bool // needs its own rule
}

// extractorVersion must go up when the values read from a resource change,
// for example when text is normalised differently. Existing resources are then indexed again.
const extractorVersion = 2

// Expression describes how the values are found. When it changes, resources are indexed again.
func (p *Param) Expression() string {
	if p.Kind == Composite {
		var lists []string
		for _, list := range p.Parts {
			var codes []string
			for _, part := range list {
				codes = append(codes, part.Code)
			}
			lists = append(lists, strings.Join(codes, "$"))
		}
		return strings.Join(lists, " | ")
	}
	s := fmt.Sprintf("v%d %s %v %v", extractorVersion, p.expression, p.Targets, p.fold)
	if p.Element != "" {
		s += " numbered by " + p.Element
	}
	return s
}

// Params returns the parameters of a resource type, in a fixed order.
func Params(resourceType string) []*Param { return params[resourceType] }

// BelongsToPatients reports whether records of a type can be part of a patient's record.
func BelongsToPatients(resourceType string) bool {
	return resourceType == "Patient" || len(compartment[resourceType]) > 0
}

// Find returns one parameter, or nil.
func Find(resourceType, code string) *Param { return byCode[resourceType+"."+code] }

// DateParam returns the parameter for a type's main date, which results are sorted by, or nil.
func DateParam(resourceType string) *Param {
	if code := mainDates[resourceType]; code != "" {
		return Find(resourceType, code)
	}
	return nil
}

// These two are kept in the resource table and can be used with every type.
var (
	idParam          = &Param{Code: "_id", Kind: Token}
	lastUpdatedParam = &Param{Code: "_lastUpdated", Kind: Date}
)

// common are the parameters that every type has.
var common = []Param{
	{Code: "_tag", Kind: Token, expression: compile("meta.tag")},
	{Code: "_security", Kind: Token, expression: compile("meta.security")},
	{Code: "_profile", Kind: URI, expression: compile("meta.profile")},
	{Code: "_source", Kind: URI, expression: compile("meta.source")},
}

// mainDates chooses the date that matters most for each type of clinical or administrative
// record. It must have one value at most. Results are sorted by it, the newest first.
var mainDates = map[string]string{
	"AllergyIntolerance": "date", "Appointment": "date", "AuditEvent": "date", "Basic": "created", "Bundle": "timestamp",
	"CarePlan": "date", "CareTeam": "date", "ChargeItem": "occurrence", "Claim": "created", "ClaimResponse": "created",
	"ClinicalImpression": "date", "Communication": "sent", "CommunicationRequest": "authored", "Composition": "date",
	"Condition": "recorded-date", "Consent": "date", "Contract": "issued", "CoverageEligibilityRequest": "created",
	"CoverageEligibilityResponse": "created", "DetectedIssue": "identified", "DeviceRequest": "authored-on",
	"DiagnosticReport": "date", "DocumentManifest": "created", "DocumentReference": "date", "Encounter": "date",
	"EpisodeOfCare": "date", "ExplanationOfBenefit": "created", "FamilyMemberHistory": "date", "Flag": "date",
	"Goal": "start-date", "ImagingStudy": "started", "Immunization": "date", "ImmunizationEvaluation": "date",
	"ImmunizationRecommendation": "date", "Invoice": "date", "List": "date", "MeasureReport": "date", "Media": "created",
	"MedicationAdministration": "effective-time", "MedicationDispense": "whenhandedover", "MedicationRequest": "authoredon",
	"MedicationStatement": "effective", "NutritionOrder": "datetime", "Observation": "date", "PaymentNotice": "created",
	"PaymentReconciliation": "created", "Procedure": "date", "Provenance": "recorded", "QuestionnaireResponse": "authored",
	"RequestGroup": "authored", "RiskAssessment": "date", "ServiceRequest": "authored", "Slot": "start",
	"Specimen": "collected", "SupplyRequest": "date", "Task": "authored-on", "VisionPrescription": "datewritten",
}

// combined are parameters that only join others, so their values are not stored twice.
var combined = map[string][]string{
	"Observation.combo-code":               {"code", "component-code"},
	"Observation.combo-value-quantity":     {"value-quantity", "component-value-quantity"},
	"Observation.combo-value-concept":      {"value-concept", "component-value-concept"},
	"Observation.combo-data-absent-reason": {"data-absent-reason", "component-data-absent-reason"},
}

// parameters.txt holds the official search parameters. Fields are separated by tabs:
//
//	type  code  kind  FHIRPath expression  reference targets
//	type  code  composite  the elements that hold all the values  the parameters it joins
//	@patient  type  the parameters that say which patients a record belongs to
//
//go:embed parameters.txt
var parametersText string

var (
	params = map[string][]*Param{}
	byCode = map[string]*Param{}

	// compartment lists the parameters that say whose record a resource is part of.
	compartment = map[string][]*Param{}
)

func init() {
	composites := map[*Param][]string{}
	for line := range strings.Lines(parametersText) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		switch {
		case f[0] == "@patient" && f[1] != "Patient":
			// FHIR also puts a patient in the records of the patients it links to. A Patient
			// belongs only to itself here, because the link may be to a different person.
			for _, code := range strings.Split(f[2], "|") {
				if p := Find(f[1], code); p != nil {
					compartment[f[1]] = append(compartment[f[1]], p)
				}
			}
		case len(f) > 2 && f[2] == string(Composite) && fhir.IsType(f[0]):
			p := &Param{Type: f[0], Code: f[1], Kind: Composite}
			composites[p] = f
			add(p)
		case line[0] != '#' && line[0] != '@' && fhir.IsType(f[0]):
			p := &Param{Type: f[0], Code: f[1], Kind: Kind(f[2]), Expands: combined[f[0]+"."+f[1]], expression: compile(f[3])}
			if f[4] != "" {
				p.Targets = strings.Split(f[4], "|")
			}
			if strings.HasSuffix(f[3], "resolve() is Patient)") && !strings.Contains(f[3], " | ") {
				p.Targets = []string{"Patient"} // the official list also has Group, which can't match
			}
			p.fold = slices.Contains([]string{"telecom", "phone", "email"}, p.Code)
			p.Links = p.Kind == Reference && links(f[3])
			p.deceased = p.Type == "Patient" && p.Code == "deceased"
			add(p)
		}
	}
	for p, f := range composites {
		p.join(strings.Split(f[3], " | "), strings.Split(f[4], "|"))
	}
	for _, typ := range fhir.Types {
		for _, p := range common {
			p.Type = typ
			add(&p)
		}
		promote(typ)
	}
}

// join fills in the parts of a composite. elements are the paths that hold all of its values.
func (p *Param) join(elements, codes []string) {
	first := Find(p.Type, codes[0])
	for i := range max(1, len(first.Expands)) { // such as combo-code: first code, then component-code
		var list []*Param
		for _, code := range codes {
			part := Find(p.Type, code)
			if part.Expands != nil {
				part = Find(p.Type, part.Expands[i])
			}
			for _, path := range elements {
				if path != p.Type && !fhir.SingleValue(path) && strings.Contains(part.expression.String(), path+".") {
					part.Element = strings.TrimPrefix(path, p.Type+".")
				}
			}
			list = append(list, part)
		}
		p.Parts = append(p.Parts, list)
	}
}

// links reports whether an expression finds elements of the type Reference.
func links(expression string) bool {
	for _, part := range strings.Split(expression, " | ") {
		if strings.HasSuffix(part, " as Reference)") || part == "Consent.source" {
			return true
		}
		path, _, _ := strings.Cut(part, ".where(")
		if fhir.TypeOf(path) == "Reference" {
			return true
		}
	}
	return false
}

func add(p *Param) {
	params[p.Type] = append(params[p.Type], p)
	byCode[p.Type+"."+p.Code] = p
}

// promote chooses the parameters whose values are kept in the resource table.
func promote(typ string) {
	path := func(p *Param) string {
		return strings.TrimSuffix(p.expression.String(), ".where(resolve() is Patient)")
	}
	patient, subject := Find(typ, "patient"), Find(typ, "subject")
	if patient == nil {
		patient = subject
	}
	// The column holds one patient, so an element with several can't use it.
	if patient != nil && fhir.SingleValue(path(patient)) {
		patient.Promoted = PatientColumn
		if subject != nil && path(subject) == path(patient) {
			subject.Promoted = PatientColumn
		}
	}
	if code := Find(typ, "code"); code != nil && code.Kind == Token {
		code.Promoted = CodeColumn
	}
	if date := DateParam(typ); date != nil {
		date.Promoted = DateColumn
	}
	if typ == "Observation" {
		Find(typ, "value-quantity").Promoted = ValueColumn
	}
}

func compile(source string) *fhir.Expression {
	x, err := fhir.Compile(source)
	if err != nil {
		panic("search parameter: " + err.Error()) // built into the program, so a test catches this
	}
	return x
}
