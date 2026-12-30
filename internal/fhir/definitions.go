package fhir

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// definitions.txt holds the official FHIR definitions in a short form. Fields are separated by tabs:
//
//	@type    Patient.link  BackboneElement            a type and the type it builds on
//	other    Reference     !          Patient|...     an element: name, types, ! required and * repeats, value set, reference targets
//	@rule    pat-1         element    expression text a rule for the type, or for one element of it
//	@values  link-type                                a value set, followed by lines with a system and its codes
//
//go:generate go run ./generate definitions.json.zip
//go:embed definitions.txt
var definitionsText string

// definition describes one FHIR type, including what it inherits.
type definition struct {
	name     string
	base     string // such as DomainResource
	elements map[string]*element
	order    []string            // the names of the elements as XML orders them
	choices  map[string][]string // for an element such as value[x]: "value" and its names in JSON
	required []string            // choices of which one must be present
	rules    []*rule
}

type element struct {
	typ      string
	repeats  bool
	required bool
	values   *valueSet
	targets  []string // the types a reference may point to; empty means any
	rules    []*rule
}

// A rule is a condition from the FHIR specification that must hold.
type rule struct {
	key, human string
	expression *Expression
	needs      string // the rule always holds without this element
}

type valueSet struct {
	name  string
	codes map[string][]string // by code system
	any   map[string]bool     // every code, for elements that are only a code

	systems map[string]string // the code system of each code
	list    []string          // the same, in order
}

var (
	definitions = map[string]*definition{}

	// Types are the resource types the server stores, in alphabetical order.
	Types []string

	stored   = map[string]bool{}
	coreSets = map[string]*valueSet{} // the value sets that FHIR requires, by name
)

// notStored are resource types that would mislead: Parameters is only used in requests, and
// saving a Subscription would suggest that someone gets notified. Webhooks do that instead.
var notStored = []string{"Parameters", "Subscription"}

// IsType reports whether the server stores a resource type.
func IsType(name string) bool { return stored[name] }

// IsResource reports whether name is any FHIR resource type.
func IsResource(name string) bool { return name != "" && isA(name, "Resource") && !isAbstract(name) }

func isAbstract(name string) bool { return name == "Resource" || name == "DomainResource" }

// isA reports whether typ is want or builds on it.
func isA(typ, want string) bool {
	for typ != "" {
		if typ == want {
			return true
		}
		if d := definitions[typ]; d != nil {
			typ = d.base
		} else {
			typ = primitiveBases[typ]
		}
	}
	return false
}

var primitiveBases = map[string]string{
	"code": "string", "id": "string", "markdown": "string",
	"url": "uri", "canonical": "uri", "uuid": "uri", "oid": "uri",
	"positiveInt": "integer", "unsignedInt": "integer",
}

func init() {
	if err := loadDefinitions(definitionsText); err != nil {
		panic("definitions.txt: " + err.Error()) // built into the program, so a test catches this
	}
}

func loadDefinitions(text string) error {
	sets := coreSets
	wanted := map[*element]string{}
	var d *definition
	var set *valueSet
	for line := range strings.Lines(text) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		switch {
		case strings.HasPrefix(line, "#"):
		case f[0] == "@type":
			d, set = &definition{name: f[1], base: f[2], elements: map[string]*element{}, choices: map[string][]string{}}, nil
			definitions[d.name] = d
		case f[0] == "@rule" && (f[1] == "dom-3" || f[1] == "ref-1"):
			// The validator checks these itself. As written they compare every part of a resource
			// with every contained resource, which is slow for large ones.
		case f[0] == "@rule":
			x, err := Compile(f[3])
			if err != nil {
				return fmt.Errorf("rule %s: %w", f[1], err)
			}
			r := &rule{key: f[1], human: f[4], expression: x}
			coreRules[r.key] = true
			if strings.HasPrefix(f[3], "contained.") {
				r.needs = "contained"
			}
			if f[2] == "" {
				d.rules = append(d.rules, r)
				continue
			}
			for _, name := range d.names(f[2]) {
				d.elements[name].rules = append(d.elements[name].rules, r)
			}
		case f[0] == "@values":
			d, set = nil, &valueSet{name: f[1], codes: map[string][]string{}, any: map[string]bool{}, systems: map[string]string{}}
			if len(f) == 2 { // otherwise the codes are not part of FHIR
				sets[f[1]] = set
			}
		case set != nil:
			set.codes[f[0]] = append(set.codes[f[0]], f[1:]...)
			for _, code := range f[1:] {
				if !set.any[code] {
					set.any[code] = true
					set.systems[code] = f[0]
					set.list = append(set.list, code)
				}
			}
		default:
			choice, isChoice := strings.CutSuffix(f[0], "[x]")
			for _, typ := range strings.Split(f[1], "|") {
				e := &element{typ: typ, repeats: strings.Contains(f[2], "*"), required: strings.Contains(f[2], "!")}
				if f[4] != "" {
					e.targets = strings.Split(f[4], "|")
				}
				if f[3] != "" {
					wanted[e] = f[3]
				}
				name := f[0]
				if isChoice {
					if e.required {
						e.required = false
						if len(d.choices[choice]) == 0 {
							d.required = append(d.required, choice)
						}
					}
					if typ == "SimpleQuantity" || typ == "MoneyQuantity" {
						typ = "Quantity"
					}
					name = choice + strings.ToUpper(typ[:1]) + typ[1:]
					d.choices[choice] = append(d.choices[choice], name)
				}
				d.elements[name] = e
				d.order = append(d.order, name)
			}
		}
	}
	for e, name := range wanted {
		e.values = sets[name]
	}
	done := map[string]bool{}
	for name := range definitions {
		if err := inherit(name, done); err != nil {
			return err
		}
		if IsResource(name) && !slices.Contains(notStored, name) {
			Types = append(Types, name)
			stored[name] = true
		}
	}
	slices.Sort(Types)
	return nil
}

// inherit copies what a type gets from the type it builds on.
func inherit(name string, done map[string]bool) error {
	d := definitions[name]
	if d == nil {
		return fmt.Errorf("unknown type %q", name)
	}
	if done[name] || d.base == "" {
		return nil
	}
	done[name] = true
	if err := inherit(d.base, done); err != nil {
		return err
	}
	base := definitions[d.base]
	own := d.order
	d.order = slices.Clone(base.order)
	for _, name := range own {
		if base.elements[name] == nil {
			d.order = append(d.order, name)
		}
	}
	for name, e := range base.elements {
		if d.elements[name] == nil {
			d.elements[name] = e
		}
	}
	for name, list := range base.choices {
		if d.choices[name] == nil {
			d.choices[name] = list
		}
	}
	d.required = append(d.required, base.required...)
	d.rules = append(slices.Clone(base.rules), d.rules...)
	return nil
}

// names returns the names in JSON of an element, which are several for one like value[x].
func (d *definition) names(name string) []string {
	if choice, ok := strings.CutSuffix(name, "[x]"); ok {
		return d.choices[choice]
	}
	return []string{name}
}

// choice returns the element that a name in JSON is a choice of: "value" for "valueString".
func (d *definition) choice(name string) string {
	for i, r := range name {
		if unicode.IsUpper(r) && slices.Contains(d.choices[name[:i]], name) {
			return name[:i]
		}
	}
	return ""
}

// has reports whether a code belongs to the set. Without a system only the code is compared.
func (s *valueSet) has(system, code string) bool { return slices.Contains(s.codes[system], code) }

// SingleValue reports whether a simple path such as "Encounter.period" exists and can have only one value.
func SingleValue(path string) bool {
	typ, repeats := follow(path)
	return typ != "" && !repeats
}

// TypeOf returns the data type at the end of a simple path, or "" if there is no such path.
func TypeOf(path string) string {
	typ, _ := follow(path)
	return typ
}

func follow(path string) (typ string, repeats bool) {
	typ, rest, _ := strings.Cut(path, ".")
	for _, name := range strings.Split(rest, ".") {
		d := definitions[typ]
		if d == nil {
			return "", false
		}
		if names := d.choices[name]; len(names) > 0 {
			name = names[0]
		}
		e := d.elements[name]
		if e == nil {
			return "", false
		}
		typ = e.typ
		repeats = repeats || e.repeats
	}
	return typ, repeats
}
