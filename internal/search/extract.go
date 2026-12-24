package search

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openfmr/openfmr/internal/fhir"
)

// Values are everything about one resource that can be searched.
type Values struct {
	Tokens     []TokenValue
	Strings    []StringValue
	Dates      []DateValue
	Quantities []QuantityValue
	References []ReferenceValue
	URIs       []URIValue

	Compartment []string // ids of the patients whose record this belongs to

	// For the promoted columns.
	Patient string         // id of a patient on this server
	Codes   []TokenValue   // the first goes in the resource row, the rest in resource_extra_code
	When    *Range         // the date
	Amount  *QuantityValue // the value; also in Quantities
}

// TokenValue is a code, with the system that defines it if there is one.
type TokenValue struct{ Param, System, Code string }

// StringValue is text, prepared for matching and as it was written.
type StringValue struct{ Param, Norm, Exact string }

// DateValue is a period of time.
type DateValue struct {
	Param string
	Range
}

// QuantityValue is an amount. Low and High differ when only a limit is known, such as "< 5".
type QuantityValue struct {
	Param, System, Unit string
	Low, High           *Number // nil means no limit
}

// ReferenceValue points to a resource: Type and ID on this server, or URL elsewhere.
type ReferenceValue struct{ Param, Type, ID, URL string }

// URIValue is a web address or other URI.
type URIValue struct{ Param, URI string }

// Index entries have a size limit in PostgreSQL.
const maxIndexed = 1000

// Extract reads all search values from a valid resource. base is the FHIR address of the
// tenant, and zone is used for dates that have no time zone.
func Extract(resourceType string, o fhir.Object, base string, zone *time.Location) (*Values, []fhir.Issue) {
	x := &extractor{base: base, zone: zone, values: &Values{}}
	for _, p := range Params(resourceType) {
		if p.special == "deceased" {
			x.deceased(p, o)
		}
		for _, path := range p.Paths {
			for _, v := range fhir.Find(resourceType, o, path) {
				x.value(p, v)
			}
		}
	}
	v := x.values
	for _, path := range compartmentPaths[resourceType] {
		for _, t := range fhir.Find(resourceType, o, path) {
			if r, ok := parseReference(str(t.Value), base); ok && r.Type == "Patient" {
				v.Compartment = append(v.Compartment, r.ID)
			}
		}
	}
	v.Compartment = unique(v.Compartment)
	v.Tokens = unique(v.Tokens)
	v.Codes = unique(v.Codes)
	v.Strings = unique(v.Strings)
	v.References = unique(v.References)
	v.URIs = unique(v.URIs)
	return v, x.issues
}

// compartmentPaths come from the FHIR Patient compartment. A Patient always belongs to itself.
var compartmentPaths = map[string][]string{
	"Observation": {"subject.reference", "performer.reference"},
}

type extractor struct {
	base   string
	zone   *time.Location
	values *Values
	issues []fhir.Issue
}

func (x *extractor) value(p *Param, t fhir.Typed) {
	o, _ := t.Value.(fhir.Object)
	switch p.Kind {
	case Token:
		x.token(p, t)
	case String:
		if o == nil {
			x.text(p, t.Value)
			return
		}
		for _, part := range []string{"text", "family", "given", "prefix", "suffix", "line", "city", "district", "state", "postalCode", "country"} {
			if list, ok := o[part].([]any); ok {
				for _, item := range list {
					x.text(p, item)
				}
			} else {
				x.text(p, o[part])
			}
		}
	case Date:
		if r, ok := x.period(t); ok && p.Promoted == DateColumn {
			x.values.When = &r
		} else if ok {
			x.values.Dates = append(x.values.Dates, DateValue{p.Code, r})
		}
	case Quantity:
		x.quantity(p, o)
	case Reference:
		x.reference(p, str(o["reference"]))
	case URI:
		if s := str(t.Value); s != "" && x.fits(p, s) {
			x.values.URIs = append(x.values.URIs, URIValue{p.Code, s})
		}
	}
}

func (x *extractor) token(p *Param, t fhir.Typed) {
	add := func(system, code string) {
		if p.fold {
			code = strings.ToLower(code)
		}
		if code == "" || !x.fits(p, code) || !x.fits(p, system) {
			return
		}
		v := TokenValue{p.Code, system, code}
		if p.Promoted == CodeColumn {
			x.values.Codes = append(x.values.Codes, v)
		} else {
			x.values.Tokens = append(x.values.Tokens, v)
		}
	}
	o, _ := t.Value.(fhir.Object)
	switch t.Type {
	case "CodeableConcept":
		list, _ := o["coding"].([]any)
		for _, c := range list {
			c, _ := c.(fhir.Object)
			add(str(c["system"]), str(c["code"]))
		}
	case "Coding":
		add(str(o["system"]), str(o["code"]))
	case "Identifier":
		add(str(o["system"]), str(o["value"]))
	case "ContactPoint":
		add("", str(o["value"]))
	default:
		add(p.system, fmt.Sprint(t.Value)) // a code or a boolean
	}
}

// deceased is true when there is a date of death, and false when nothing is said.
func (x *extractor) deceased(p *Param, o fhir.Object) {
	_, hasDate := o["deceasedDateTime"]
	x.values.Tokens = append(x.values.Tokens, TokenValue{p.Code, "", fmt.Sprint(hasDate || o["deceasedBoolean"] == true)})
}

func (x *extractor) text(p *Param, v any) {
	s := str(v)
	if n := Normalize(s); n != "" {
		x.values.Strings = append(x.values.Strings, StringValue{p.Code, cut(n), s})
	}
}

func (x *extractor) period(t fhir.Typed) (Range, bool) {
	o, _ := t.Value.(fhir.Object)
	switch t.Type {
	case "Period":
		start, startErr := ParseTime(str(o["start"]), x.zone)
		end, endErr := ParseTime(str(o["end"]), x.zone)
		if startErr == nil && endErr == nil && end.High.Before(start.Low) {
			x.issues = append(x.issues, fhir.Issue{Path: "Period", Message: "must not end before it starts"})
			return Range{}, false
		}
		return Range{start.Low, end.High}, startErr == nil || endErr == nil
	case "Timing": // from the first event to the last
		var r Range
		list, _ := o["event"].([]any)
		for _, e := range list {
			if one, err := ParseTime(str(e), x.zone); err == nil {
				if r.Low.IsZero() || one.Low.Before(r.Low) {
					r.Low = one.Low
				}
				if one.High.After(r.High) {
					r.High = one.High
				}
			}
		}
		return r, !r.Low.IsZero()
	}
	r, err := ParseTime(str(t.Value), x.zone)
	return r, err == nil
}

func (x *extractor) quantity(p *Param, o fhir.Object) {
	n, err := ParseNumber(fmt.Sprint(o["value"]))
	if err != nil {
		return // a quantity without a value
	}
	v := QuantityValue{Param: p.Code, System: str(o["system"]), Unit: str(o["code"]), Low: &n, High: &n}
	switch o["comparator"] {
	case "<", "<=":
		v.Low = nil
	case ">", ">=":
		v.High = nil
	}
	unit := str(o["unit"])
	if !x.fits(p, v.System) || !x.fits(p, v.Unit) || !x.fits(p, unit) {
		return
	}
	if v.Unit == "" {
		v.System, v.Unit, unit = "", unit, ""
	}
	x.values.Quantities = append(x.values.Quantities, v)
	if p.Promoted == ValueColumn {
		x.values.Amount = &v
	}
	// A search for "||mg" also matches the unit as people write it.
	if unit != "" && unit != v.Unit {
		v.System, v.Unit = "", unit
		x.values.Quantities = append(x.values.Quantities, v)
	}
}

func (x *extractor) reference(p *Param, s string) {
	r, ok := parseReference(s, x.base)
	if !ok || r.Type != "" && len(p.targets) > 0 && !slices.Contains(p.targets, r.Type) {
		return
	}
	if p.Promoted == PatientColumn && r.Type == "Patient" {
		x.values.Patient = r.ID
		return
	}
	r.Param = p.Code
	x.values.References = append(x.values.References, r)
}

var localReference = regexp.MustCompile(`^([A-Z][A-Za-z]+)/([A-Za-z0-9.-]{1,64})(?:/_history/[A-Za-z0-9.-]{1,64})?$`)

func parseReference(s, base string) (ReferenceValue, bool) {
	if s == "" || strings.HasPrefix(s, "#") { // "#" points inside the same resource
		return ReferenceValue{}, false
	}
	if m := localReference.FindStringSubmatch(strings.TrimPrefix(s, base+"/")); m != nil {
		return ReferenceValue{Type: m[1], ID: m[2]}, true
	}
	return ReferenceValue{URL: s}, true
}

func (x *extractor) fits(p *Param, s string) bool {
	if len(s) <= maxIndexed {
		return true
	}
	x.issues = append(x.issues, fhir.Issue{Path: p.Type, Message: fmt.Sprintf("a value used by the search parameter %s is longer than %d bytes", p.Code, maxIndexed)})
	return false
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func unique[T comparable](list []T) []T {
	seen := map[T]bool{}
	return slices.DeleteFunc(list, func(v T) bool {
		if seen[v] {
			return true
		}
		seen[v] = true
		return false
	})
}
