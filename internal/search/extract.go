package search

import (
	"fmt"
	"maps"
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

	Ties   []Tie // of its patient to organisations and places
	NoTies bool  // the record says that it was never true, so its earlier ties weren't either

	// For the promoted columns.
	Patient string         // id of a patient on this server
	Codes   []TokenValue   // the first goes in the resource row, the rest in resource_extra_code
	When    *Range         // the date
	Amount  *QuantityValue // the value; also in Quantities
}

// TokenValue is a code, with the system that defines it if there is one.
//
// Part, here and below, is the number of the repeated element it came from, counted from 1.
// It is 0 when no composite parameter needs it.
type TokenValue struct {
	Param, System, Code string
	Part                int
}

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
	Part                int
}

// ReferenceValue points to a resource: Type and ID on this server, or URL elsewhere.
type ReferenceValue struct {
	Param, Type, ID, URL string
	Part                 int
}

// URIValue is a web address or other URI.
type URIValue struct{ Param, URI string }

// Index entries have a size limit in PostgreSQL.
const maxIndexed = 1000

// Extract reads all search values from a valid resource. base is the FHIR address of the
// tenant, and zone is used for dates that have no time zone.
func Extract(resourceType string, o fhir.Object, base string, zone *time.Location) (*Values, []fhir.Issue) {
	x := &extractor{base: base, zone: zone, values: &Values{}}
	if issues := x.read(resourceType, o, Params(resourceType)); issues != nil {
		return nil, issues
	}
	x.ties(resourceType, o)
	return x.values.unique(), x.issues
}

// read finds the values of some parameters. What it returns means that nothing could be read.
func (x *extractor) read(resourceType string, o fhir.Object, params []*Param) []fhir.Issue {
	v := x.values
	for _, p := range params {
		if p.Expands != nil || p.Kind == Composite {
			continue
		}
		if p.deceased {
			x.deceased(p, o)
			continue
		}
		var found []fhir.Item
		for i, o := range elements(o, p.Element) {
			items, err := p.expression.Find(resourceType, o)
			if err != nil {
				return []fhir.Issue{{Path: resourceType, Message: "the search parameter " + p.Code + ": " + err.Error()}}
			}
			if p.Element != "" {
				x.part = i + 1
			}
			for _, it := range items {
				x.value(p, it)
			}
			found = append(found, items...)
		}
		x.part = 0
		if slices.Contains(compartment[resourceType], p) {
			for _, it := range found {
				ref, _ := it.Value.(fhir.Object)
				if r, ok := parseReference(str(ref["reference"]), x.base); ok && r.Type == "Patient" {
					v.Compartment = append(v.Compartment, r.ID)
				}
			}
		}
	}
	return nil
}

func (v *Values) unique() *Values {
	v.Compartment = unique(v.Compartment)
	v.Tokens = unique(v.Tokens)
	v.Codes = unique(v.Codes)
	v.Strings = unique(v.Strings)
	v.References = unique(v.References)
	v.URIs = unique(v.URIs)
	return v
}

// elements returns the resource once for each item in a list, with only that item in the list.
// Without a name it returns the resource as it is.
func elements(o fhir.Object, name string) []fhir.Object {
	if name == "" {
		return []fhir.Object{o}
	}
	list, _ := o[name].([]any)
	var all []fhir.Object
	for _, item := range list {
		one := maps.Clone(o)
		one[name] = []any{item}
		all = append(all, one)
	}
	return all
}

type extractor struct {
	part   int // see TokenValue
	base   string
	zone   *time.Location
	values *Values
	issues []fhir.Issue
}

func (x *extractor) value(p *Param, t fhir.Item) {
	o, _ := t.Value.(fhir.Object)
	if t.Value == nil {
		return // a simple value that only has extensions
	}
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
	case Quantity, Numeric:
		x.amount(p, t)
	case Reference:
		if o == nil { // a canonical address, which may name a version after a |
			address := str(t.Value)
			x.reference(p, address)
			if plain, _, versioned := strings.Cut(address, "|"); versioned {
				x.reference(p, plain)
			}
			return
		}
		x.reference(p, str(o["reference"]))
	case URI:
		if s := str(t.Value); s != "" && x.fits(p, s) {
			x.values.URIs = append(x.values.URIs, URIValue{p.Code, s})
		}
	}
}

func (x *extractor) token(p *Param, t fhir.Item) {
	add := func(system, code string) {
		if p.fold {
			code = strings.ToLower(code)
		}
		if code == "" || !x.fits(p, code) || !x.fits(p, system) {
			return
		}
		v := TokenValue{p.Code, system, code, x.part}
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
		if o != nil {
			return // a package can name any element, also one without a code
		}
		add(t.System, fmt.Sprint(t.Value)) // a code or a boolean
	}
}

// deceased is true when there is a date of death, and false when nothing is said.
func (x *extractor) deceased(p *Param, o fhir.Object) {
	_, hasDate := o["deceasedDateTime"]
	x.values.Tokens = append(x.values.Tokens, TokenValue{Param: p.Code, Code: fmt.Sprint(hasDate || o["deceasedBoolean"] == true)})
}

func (x *extractor) text(p *Param, v any) {
	s := str(v)
	if n := Normalize(s); n != "" {
		x.values.Strings = append(x.values.Strings, StringValue{p.Code, cut(n), s})
	}
}

func (x *extractor) period(t fhir.Item) (Range, bool) {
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
		if r.Low.IsZero() {
			repeat, _ := o["repeat"].(fhir.Object)
			if bounds, ok := repeat["boundsPeriod"]; ok {
				return x.period(fhir.Item{Type: "Period", Value: bounds})
			}
		}
		return r, !r.Low.IsZero()
	}
	r, err := ParseTime(str(t.Value), x.zone)
	return r, err == nil
}

// amount reads every kind of value that a number or quantity parameter can find.
func (x *extractor) amount(p *Param, t fhir.Item) {
	o, _ := t.Value.(fhir.Object)
	switch t.Type {
	case "decimal", "integer", "positiveInt", "unsignedInt":
		x.quantity(p, fhir.Object{"value": t.Value})
	case "Money":
		x.quantity(p, fhir.Object{"value": o["value"], "system": "urn:iso:std:iso:4217", "code": o["currency"]})
	case "Range":
		x.limits(p, o)
	case "SampledData": // a series of measurements, not one amount
	default:
		x.quantity(p, o)
	}
}

// limits saves a Range, of which either end may be missing.
func (x *extractor) limits(p *Param, o fhir.Object) {
	low, _ := o["low"].(fhir.Object)
	high, _ := o["high"].(fhir.Object)
	unit := low
	if unit == nil {
		unit = high
	}
	v := QuantityValue{Param: p.Code, System: str(unit["system"]), Unit: str(unit["code"]), Part: x.part}
	if v.Unit == "" {
		v.System, v.Unit = "", str(unit["unit"])
	}
	if n, err := ParseNumber(fmt.Sprint(low["value"])); err == nil {
		v.Low = &n
	}
	if n, err := ParseNumber(fmt.Sprint(high["value"])); err == nil {
		v.High = &n
	}
	if v.Low == nil && v.High == nil || !x.fits(p, v.System) || !x.fits(p, v.Unit) {
		return
	}
	if v.Low != nil && v.High != nil && v.Low.rat().Cmp(v.High.rat()) > 0 {
		x.issues = append(x.issues, fhir.Issue{Path: p.Type, Message: "a range must not have a low value above its high value"})
		return
	}
	x.values.Quantities = append(x.values.Quantities, v)
}

func (x *extractor) quantity(p *Param, o fhir.Object) {
	n, err := ParseNumber(fmt.Sprint(o["value"]))
	if err != nil {
		return // a quantity without a value
	}
	v := QuantityValue{Param: p.Code, System: str(o["system"]), Unit: str(o["code"]), Low: &n, High: &n, Part: x.part}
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
	if !ok || r.Type != "" && len(p.Targets) > 0 && !slices.Contains(p.Targets, r.Type) {
		return
	}
	if p.Promoted == PatientColumn && r.Type == "Patient" {
		x.values.Patient = r.ID
		return
	}
	r.Param, r.Part = p.Code, x.part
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
	x.issues = append(x.issues, fhir.Issue{Path: p.Type, Message: fmt.Sprintf("a value used by the search parameter %s is longer than %d bytes", p.Code, maxIndexed), Local: true})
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
