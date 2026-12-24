// Package search knows the FHIR search parameters: how to read their values from
// a resource, and how to understand a search request. It does not talk to the database.
package search

import (
	"fmt"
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
	Quantity  Kind = "quantity"
	Reference Kind = "reference"
	URI       Kind = "uri"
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
	Paths    []string // where the values are; see fhir.Find
	Promoted Promoted // empty for most parameters
	Expands  []string // this parameter means any of these others, and stores nothing itself

	system  string   // the code system of a plain code, such as gender
	targets []string // the resource types a reference may point to; empty means any
	fold    bool     // ignore upper and lower case in a token
	special string   // values that need their own rule
}

// extractorVersion must go up when the values read from a resource change,
// for example when text is normalised differently. Existing resources are then indexed again.
const extractorVersion = 1

// Expression describes how the values are found. When it changes, resources are indexed again.
func (p *Param) Expression() string {
	return fmt.Sprintf("v%d %s %s %s %v %v", extractorVersion, strings.Join(p.Paths, " | "), p.special, p.system, p.targets, p.fold)
}

// Params returns the parameters of a resource type, in a fixed order.
func Params(resourceType string) []*Param { return params[resourceType] }

// Find returns one parameter, or nil.
func Find(resourceType, code string) *Param {
	for _, p := range params[resourceType] {
		if p.Code == code {
			return p
		}
	}
	return nil
}

// These two are kept in the resource table and can be used with every type.
var (
	idParam          = &Param{Code: "_id", Kind: Token}
	lastUpdatedParam = &Param{Code: "_lastUpdated", Kind: Date}
)

var common = []Param{
	{Code: "_tag", Kind: Token, Paths: []string{"meta.tag"}},
	{Code: "_security", Kind: Token, Paths: []string{"meta.security"}},
	{Code: "_profile", Kind: URI, Paths: []string{"meta.profile"}},
}

var params = build(map[string][]Param{
	"Patient": {
		{Code: "identifier", Kind: Token, Paths: []string{"identifier"}},
		{Code: "active", Kind: Token, Paths: []string{"active"}},
		{Code: "name", Kind: String, Paths: []string{"name"}},
		{Code: "family", Kind: String, Paths: []string{"name.family"}},
		{Code: "given", Kind: String, Paths: []string{"name.given"}},
		{Code: "telecom", Kind: Token, Paths: []string{"telecom"}, fold: true},
		{Code: "phone", Kind: Token, Paths: []string{"telecom[system=phone]"}, fold: true},
		{Code: "email", Kind: Token, Paths: []string{"telecom[system=email]"}, fold: true},
		{Code: "gender", Kind: Token, Paths: []string{"gender"}, system: "http://hl7.org/fhir/administrative-gender"},
		{Code: "birthdate", Kind: Date, Paths: []string{"birthDate"}},
		{Code: "death-date", Kind: Date, Paths: []string{"deceasedDateTime"}},
		{Code: "deceased", Kind: Token, special: "deceased"},
		{Code: "address", Kind: String, Paths: []string{"address"}},
		{Code: "address-city", Kind: String, Paths: []string{"address.city"}},
		{Code: "address-state", Kind: String, Paths: []string{"address.state"}},
		{Code: "address-country", Kind: String, Paths: []string{"address.country"}},
		{Code: "address-postalcode", Kind: String, Paths: []string{"address.postalCode"}},
		{Code: "address-use", Kind: Token, Paths: []string{"address.use"}, system: "http://hl7.org/fhir/address-use"},
		{Code: "language", Kind: Token, Paths: []string{"communication.language"}},
		{Code: "general-practitioner", Kind: Reference, Paths: []string{"generalPractitioner"}},
		{Code: "organization", Kind: Reference, Paths: []string{"managingOrganization"}, targets: []string{"Organization"}},
		{Code: "link", Kind: Reference, Paths: []string{"link.other"}},
	},
	"Observation": {
		{Code: "identifier", Kind: Token, Paths: []string{"identifier"}},
		{Code: "status", Kind: Token, Paths: []string{"status"}, system: "http://hl7.org/fhir/observation-status"},
		{Code: "category", Kind: Token, Paths: []string{"category"}},
		{Code: "code", Kind: Token, Paths: []string{"code"}, Promoted: CodeColumn},
		{Code: "patient", Kind: Reference, Paths: []string{"subject"}, Promoted: PatientColumn, targets: []string{"Patient"}},
		{Code: "subject", Kind: Reference, Paths: []string{"subject"}, Promoted: PatientColumn},
		{Code: "date", Kind: Date, Paths: []string{"effectiveDateTime", "effectivePeriod", "effectiveInstant", "effectiveTiming"}, Promoted: DateColumn},
		{Code: "value-quantity", Kind: Quantity, Paths: []string{"valueQuantity"}, Promoted: ValueColumn},
		{Code: "value-concept", Kind: Token, Paths: []string{"valueCodeableConcept"}},
		{Code: "value-string", Kind: String, Paths: []string{"valueString", "valueCodeableConcept.text"}},
		{Code: "value-date", Kind: Date, Paths: []string{"valueDateTime", "valuePeriod"}},
		{Code: "data-absent-reason", Kind: Token, Paths: []string{"dataAbsentReason"}},
		{Code: "method", Kind: Token, Paths: []string{"method"}},
		{Code: "component-code", Kind: Token, Paths: []string{"component.code"}},
		{Code: "component-value-quantity", Kind: Quantity, Paths: []string{"component.valueQuantity"}},
		{Code: "component-value-concept", Kind: Token, Paths: []string{"component.valueCodeableConcept"}},
		{Code: "component-data-absent-reason", Kind: Token, Paths: []string{"component.dataAbsentReason"}},
		{Code: "combo-code", Kind: Token, Expands: []string{"code", "component-code"}},
		{Code: "combo-value-quantity", Kind: Quantity, Expands: []string{"value-quantity", "component-value-quantity"}},
		{Code: "combo-value-concept", Kind: Token, Expands: []string{"value-concept", "component-value-concept"}},
		{Code: "combo-data-absent-reason", Kind: Token, Expands: []string{"data-absent-reason", "component-data-absent-reason"}},
		{Code: "encounter", Kind: Reference, Paths: []string{"encounter"}, targets: []string{"Encounter"}},
		{Code: "performer", Kind: Reference, Paths: []string{"performer"}},
		{Code: "based-on", Kind: Reference, Paths: []string{"basedOn"}},
		{Code: "part-of", Kind: Reference, Paths: []string{"partOf"}},
		{Code: "focus", Kind: Reference, Paths: []string{"focus"}},
		{Code: "has-member", Kind: Reference, Paths: []string{"hasMember"}},
		{Code: "derived-from", Kind: Reference, Paths: []string{"derivedFrom"}},
		{Code: "specimen", Kind: Reference, Paths: []string{"specimen"}, targets: []string{"Specimen"}},
		{Code: "device", Kind: Reference, Paths: []string{"device"}},
	},
})

func build(source map[string][]Param) map[string][]*Param {
	all := map[string][]*Param{}
	for _, typ := range fhir.Types {
		for _, p := range append(source[typ], common...) {
			p.Type = typ
			all[typ] = append(all[typ], &p)
		}
	}
	return all
}
