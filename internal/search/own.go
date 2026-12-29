package search

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openfmr/openfmr/internal/fhir"
)

// Set has the search parameters of one tenant: those that FHIR defines, and its own from packages.
// nil has only the former.
type Set struct {
	own    map[string][]*Param
	all    map[string][]*Param // for the types in own
	byCode map[string]*Param
}

// NewSet returns a Set with these parameters of its own.
func NewSet(own []*Param) *Set {
	s := &Set{own: map[string][]*Param{}, all: map[string][]*Param{}, byCode: map[string]*Param{}}
	for _, p := range own {
		s.own[p.Type] = append(s.own[p.Type], p)
		s.byCode[p.Type+"."+p.Code] = p
	}
	for typ, list := range s.own {
		s.all[typ] = slices.Concat(params[typ], list)
	}
	return s
}

// Params returns the parameters of a resource type, in a fixed order.
func (s *Set) Params(resourceType string) []*Param {
	if s != nil && s.all[resourceType] != nil {
		return s.all[resourceType]
	}
	return params[resourceType]
}

// Own returns those that come from packages.
func (s *Set) Own(resourceType string) []*Param {
	if s == nil {
		return nil
	}
	return s.own[resourceType]
}

// Find returns one parameter, or nil. Those of FHIR come first.
func (s *Set) Find(resourceType, code string) *Param {
	if p := Find(resourceType, code); p != nil || s == nil {
		return p
	}
	return s.byCode[resourceType+"."+code]
}

// Extract is like the function of the same name, but reads only the values of the tenant's own parameters.
func (s *Set) Extract(resourceType string, o fhir.Object, base string, zone *time.Location) (*Values, []fhir.Issue) {
	x := &extractor{base: base, zone: zone, values: &Values{}}
	if issues := x.read(resourceType, o, s.Own(resourceType)); issues != nil {
		return nil, issues
	}
	return x.values.unique(), x.issues
}

// Add returns the values of both.
func (v *Values) Add(more *Values) *Values {
	all := *v // which others may still use
	all.Tokens = slices.Concat(v.Tokens, more.Tokens)
	all.Strings = slices.Concat(v.Strings, more.Strings)
	all.Dates = slices.Concat(v.Dates, more.Dates)
	all.Quantities = slices.Concat(v.Quantities, more.Quantities)
	all.References = slices.Concat(v.References, more.References)
	all.URIs = slices.Concat(v.URIs, more.URIs)
	return &all
}

// Definition is a SearchParameter resource from a package.
type Definition struct {
	URL, Code, Expression string
	Kind                  Kind
	Types, Targets        []string
	Problem               string // why it can't be used
}

var goodCode = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)

// ReadDefinition understands a SearchParameter. It leaves out the types for which FHIR defines a
// parameter with the same name, because packages repeat many of those. No types means that
// there is nothing to add.
func ReadDefinition(content []byte) (d Definition) {
	var r struct {
		URL, Code, Type, Expression, Status, XPathUsage string
		Base, Target                                    []string
	}
	if json.Unmarshal(content, &r) != nil || r.Status == "retired" {
		return d
	}
	d = Definition{URL: r.URL, Code: r.Code, Kind: Kind(r.Type), Expression: strings.TrimSpace(r.Expression), Targets: r.Target}
	for _, typ := range r.Base {
		if typ == "Resource" || typ == "DomainResource" {
			d.Problem = "it is for all types of records, which is not supported"
			d.Types = []string{typ}
			break
		}
		if fhir.IsType(typ) && Find(typ, r.Code) == nil && r.Code != idParam.Code && r.Code != lastUpdatedParam.Code && !slices.Contains(d.Types, typ) {
			d.Types = append(d.Types, typ)
		}
	}
	slices.Sort(d.Types)
	if slices.Equal(d.Targets, []string{"Resource"}) {
		d.Targets = nil // any
	}
	switch {
	case d.Problem != "" || len(d.Types) == 0:
	case !goodCode.MatchString(r.Code):
		d.Problem = "its code must start with a letter and have only letters, digits, - and _"
	case r.Type == "composite" || r.Type == "special":
		d.Problem = "the type " + r.Type + " is not supported"
	case !slices.Contains([]Kind{Token, String, Date, Numeric, Quantity, Reference, URI}, d.Kind):
		d.Problem = "it has no valid type"
	case r.XPathUsage != "" && r.XPathUsage != "normal":
		d.Problem = "values that are " + r.XPathUsage + " are not supported"
	case d.Expression == "":
		d.Problem = "it has no expression, so nobody can know which values it means"
	default:
		if _, err := fhir.Compile(d.Expression); err != nil {
			d.Problem = "its expression can't be used: " + err.Error()
		}
	}
	return d
}

// NewParam returns a parameter of a tenant. id is its number in the database.
func NewParam(id int, typ, code string, kind Kind, expression string, targets []string, ready bool) (*Param, error) {
	x, err := fhir.Compile(expression)
	if err != nil {
		return nil, err
	}
	p := &Param{ID: id, Type: typ, Code: code, Kind: kind, Targets: targets, NotReady: !ready, expression: x}
	p.Links = kind == Reference && !slices.ContainsFunc(strings.Split(expression, "|"), func(path string) bool {
		t := fhir.TypeOf(strings.TrimSpace(path))
		return t == "canonical" || t == "uri"
	})
	return p, nil
}
