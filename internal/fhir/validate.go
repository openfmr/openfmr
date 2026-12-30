package fhir

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Issue is one problem in a resource. It says where, but never repeats the value.
type Issue struct {
	Code    Code   // the kind of problem
	Path    string // such as Patient.name[0].family
	Message string
	Rule    string // the name of the broken rule, such as pat-1
	Local   bool   // FHIR allows it, but this server does not save it
}

// MaxIssues is how many problems [Validate] returns at most.
const MaxIssues = 20

// Validate checks a resource against the official FHIR definitions: its elements and their types,
// required elements, required value sets, the types references may point to, and the rules
// that FHIR calls invariants. It does not check profiles or other code systems.
func Validate(resourceType string, o Object) []Issue {
	if o["resourceType"] != resourceType || !IsResource(resourceType) {
		return []Issue{{Code: WrongType, Path: "resourceType", Message: "must be " + resourceType}}
	}
	steps := maxSteps
	v := &validator{steps: &steps}
	v.resource(resourceType, resourceType, o)
	v.issues = append(v.issues, v.local...)
	if len(v.issues) > MaxIssues {
		v.issues = v.issues[:MaxIssues]
	}
	return v.issues
}

type validator struct {
	issues []Issue
	local  []Issue // kept apart, because FHIR's rules are only checked where there are no issues
	steps  *int

	// The resource being checked. Each resource in a Bundle is checked on its own,
	// but a contained resource is part of the one around it.
	scope    *scope
	current  Item            // the resource or contained resource
	internal map[string]bool // references inside the resource, such as "#org"
}

func (v *validator) add(code Code, path, message string) {
	if len(v.issues) <= MaxIssues {
		v.issues = append(v.issues, Issue{Code: code, Path: path, Message: message})
	}
}

func (v *validator) resource(path, typ string, o Object) {
	outer := *v
	v.scope = newScope(typ, o)
	v.current, v.internal = v.scope.item, map[string]bool{}
	v.object(path, typ, o)

	list, _ := o["contained"].([]any)
	for i, c := range list {
		c, _ := c.(Object)
		at := fmt.Sprintf("%s.contained[%d]", path, i)
		if id, ok := c["id"].(string); !ok {
			v.add(Required, at+".id", "is required, so that the resource around it can refer to it")
		} else if !v.internal["#"+id] && !refersToOuter(c) {
			v.add(UnusedContained, at, "nothing refers to this contained resource")
		}
	}
	v.scope, v.current, v.internal = outer.scope, outer.current, outer.internal
}

// refersToOuter reports whether a contained resource refers to the one around it.
func refersToOuter(value any) bool {
	switch value := value.(type) {
	case []any:
		return slices.ContainsFunc(value, refersToOuter)
	case Object:
		if value["reference"] == "#" {
			return true
		}
		for _, item := range value {
			if refersToOuter(item) {
				return true
			}
		}
	}
	return false
}

func (v *validator) object(path, typ string, o Object) {
	before := len(v.issues)
	d := definitions[typ]
	names := make([]string, 0, len(o))
	for name := range o {
		if name != "resourceType" || !isA(typ, "Resource") {
			names = append(names, name)
		}
	}
	if len(o) == 0 {
		v.add(Empty, path, "must not be empty")
		return
	}
	slices.Sort(names) // so that errors come in the same order every time

	for _, name := range names {
		at := path + "." + name
		// "_birthDate" holds the id and extensions of the simple value "birthDate". What XML writes as
		// an attribute has none.
		if base, ok := strings.CutPrefix(name, "_"); ok {
			if e := d.elements[base]; e != nil && primitives[e.typ] != nil && !isAttribute(typ, base) {
				v.siblings(at, e, o[name], o[base])
				continue
			}
		}
		e := d.elements[name]
		if e == nil {
			v.add(UnknownElement, printable(at), "is not an element of "+typ)
			continue
		}
		if !e.repeats {
			v.value(at, e, o[name])
			continue
		}
		list, ok := o[name].([]any)
		if !ok || len(list) == 0 {
			v.add(WrongType, at, "must be a list with at least one item")
			continue
		}
		for i, item := range list {
			at := fmt.Sprintf("%s[%d]", at, i)
			if item == nil && primitives[e.typ] != nil && hasSibling(o["_"+name], i) {
				continue // null is allowed when only an extension is given
			}
			v.value(at, e, item)
		}
	}

	has := func(name string) bool { return o[name] != nil || o["_"+name] != nil }
	var missing []string
	for name, e := range d.elements {
		if e.required && !has(name) {
			missing = append(missing, name)
		}
	}
	for choice, options := range d.choices {
		used := 0
		for _, name := range options {
			if has(name) {
				used++
			}
		}
		if used > 1 {
			v.add(TooMany, path+"."+choice+"[x]", "only one type is allowed")
		} else if used == 0 && slices.Contains(d.required, choice) {
			missing = append(missing, choice+"[x]")
		}
	}
	slices.Sort(missing)
	for _, name := range missing {
		v.add(Required, path+"."+name, "is required")
	}
	if len(v.issues) == before { // otherwise the rules would only repeat the problem
		v.rules(path, d.rules, Item{Type: typ, Value: o})
	}
}

func (v *validator) rules(path string, rules []*rule, focus Item) {
	c := &context{root: v.scope, resource: v.current, steps: v.steps}
	for _, r := range rules {
		if o, _ := focus.Value.(Object); r.needs != "" && o[r.needs] == nil {
			continue
		}
		found, err := r.expression.run(c, focus)
		if err != nil {
			v.add(TooComplex, path, err.Error())
			return
		}
		// When a rule can't be decided, such as comparing 2026 with 2026-03, the resource is not refused.
		if yes, known := truth(found); known && !yes {
			v.add(Rule, path, r.human+" ("+r.key+")")
			v.issues[len(v.issues)-1].Rule = r.key
		}
	}
}

func (v *validator) value(path string, e *element, value any) {
	before := len(v.issues)
	if check := primitives[e.typ]; check != nil {
		message := check(value)
		if message == unsafeStyle {
			if len(v.local) <= MaxIssues {
				v.local = append(v.local, Issue{Code: NotSaved, Path: path, Message: message, Local: true})
			}
			message = ""
		}
		if message != "" {
			v.add(WrongValue, path, message)
			return
		}
		if s, ok := value.(string); ok {
			if e.values != nil && !e.values.any[s] {
				v.add(NotInValueSet, path, e.values.message())
			}
			if strings.HasPrefix(s, "#") && isA(e.typ, "uri") {
				v.internal[s] = true
			}
		}
		if len(e.rules) > 0 && len(v.issues) == before {
			v.rules(path, e.rules, Item{Type: e.typ, Value: value})
		}
		return
	}
	o, ok := value.(Object)
	if !ok {
		v.add(WrongType, path, "must be an object")
		return
	}
	if e.typ == "Resource" {
		typ, _ := o["resourceType"].(string)
		switch {
		case !IsResource(typ):
			v.add(WrongType, path+".resourceType", "must be a FHIR resource type")
		case strings.HasSuffix(strings.TrimRight(path, "[]0123456789"), ".contained"):
			outer := v.current
			v.current = Item{Type: typ, Value: o}
			v.object(path, typ, o)
			v.current = outer
		default:
			v.resource(path, typ, o)
		}
		return
	}
	v.object(path, e.typ, o)
	if len(v.issues) > before {
		return
	}
	if e.typ == "Reference" {
		v.reference(path, e, o)
	}
	if e.values != nil && !e.values.hasConcept(e.typ, o) {
		v.add(NotInValueSet, path, e.values.message())
	}
	v.rules(path, e.rules, Item{Type: e.typ, Value: o})
}

func (v *validator) reference(path string, e *element, o Object) {
	s, _ := o["reference"].(string)
	typ := ReferenceType(s)
	if id, ok := strings.CutPrefix(s, "#"); ok && id != "" {
		v.internal[s] = true
		c := v.scope.contained[id]
		if c == nil {
			v.add(NoContained, path, "there is no contained resource with this id")
			return
		}
		if typ, _ = c["resourceType"].(string); !IsResource(typ) {
			return // reported where the contained resource is
		}
	}
	if s != "" && !isReference(s) {
		v.add(WrongReference, path+".reference", "must be a reference such as Patient/1, #id, or a full address")
		return
	}
	if typ != "" && len(e.targets) > 0 && !slices.ContainsFunc(e.targets, func(t string) bool { return isA(typ, t) }) {
		v.add(WrongTarget, path, "must refer to: "+strings.Join(e.targets, ", "))
	}
}

// isReference reports whether s is a full address, the id of a contained resource, or a type and an id,
// which can name a version. A search instead of an id is for transactions.
func isReference(s string) bool {
	if strings.HasPrefix(s, "#") {
		return !strings.ContainsFunc(s, unicode.IsSpace)
	}
	for _, kind := range []string{"uuid", "oid"} {
		if lower := strings.ToLower(s); strings.HasPrefix(lower, "urn:"+kind+":") {
			return urns[kind].MatchString(lower)
		}
	}
	if fullAddress.MatchString(s) {
		return true
	}
	typ, rest, _ := strings.Cut(s, "/")
	if name, query, ok := strings.Cut(s, "?"); ok && !strings.Contains(name, "/") {
		return IsResource(name) && query != "" && !strings.ContainsFunc(query, unicode.IsSpace)
	}
	id, version, versioned := strings.Cut(rest, "/_history/")
	return IsResource(typ) && ValidID(id) && (!versioned || ValidID(version))
}

// urns are the kinds of address that say nothing about where something is.
var urns = map[string]*regexp.Regexp{
	"uuid": regexp.MustCompile(`^urn:uuid:[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`),
	"oid":  regexp.MustCompile(`^urn:oid:[0-2](\.(0|[1-9][0-9]*))+$`),
}

var fullAddress = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:\S+$`)

// hasConcept reports whether a Coding, CodeableConcept or similar has a code from the set.
func (s *valueSet) hasConcept(typ string, o Object) bool {
	if typ != "CodeableConcept" {
		system, _ := o["system"].(string)
		code, _ := o["code"].(string)
		return s.has(system, code)
	}
	list, _ := o["coding"].([]any)
	return slices.ContainsFunc(list, func(c any) bool {
		coding, ok := c.(Object)
		return ok && s.hasConcept("Coding", coding)
	})
}

func (s *valueSet) message() string {
	if len(s.list) <= 15 {
		return "must be one of: " + strings.Join(s.list, ", ")
	}
	return "must be a code from the FHIR value set " + s.name
}

// siblings checks an element such as _birthDate, or a list such as _given.
func (v *validator) siblings(path string, e *element, value, base any) {
	if !e.repeats {
		v.value(path, &element{typ: "Element"}, value)
		return
	}
	list, ok := value.([]any)
	values, _ := base.([]any)
	if !ok || base != nil && len(list) != len(values) {
		v.add(WrongType, path, "must be a list as long as the list of values")
		return
	}
	for i, item := range list {
		if item != nil {
			v.value(fmt.Sprintf("%s[%d]", path, i), &element{typ: "Element"}, item)
		} else if base == nil {
			v.add(Empty, fmt.Sprintf("%s[%d]", path, i), "must not be null")
		}
	}
}

func hasSibling(value any, i int) bool {
	list, _ := value.([]any)
	return i < len(list) && list[i] != nil
}

// printable keeps an unknown element name from filling the response.
func printable(path string) string {
	if len(path) > 200 {
		path = strings.ToValidUTF8(path[:200], "") + "..."
	}
	return path
}

// primitives checks each simple FHIR type. A check returns "" when the value is right.
var primitives = map[string]func(any) string{
	"boolean": func(v any) string {
		if _, ok := v.(bool); !ok {
			return "must be true or false"
		}
		return ""
	},
	"integer":      integer(-1<<31, "must be a whole number"),
	"unsignedInt":  integer(0, "must be a whole number, 0 or more"),
	"positiveInt":  integer(1, "must be a whole number, 1 or more"),
	"decimal":      decimal,
	"string":       text(regexp.MustCompile(`\S`), "must be text that is not empty"),
	"markdown":     text(regexp.MustCompile(`\S`), "must be text that is not empty"),
	"uri":          text(regexp.MustCompile(`^\S+$`), "must be a URI without spaces"),
	"url":          text(regexp.MustCompile(`^\S+$`), "must be a URL without spaces"),
	"canonical":    text(regexp.MustCompile(`^\S+$`), "must be a URL without spaces"),
	"oid":          text(urns["oid"], "must be an OID starting with urn:oid:"),
	"uuid":         text(urns["uuid"], "must be a UUID starting with urn:uuid:"),
	"code":         text(regexp.MustCompile(`^\S+( \S+)*$`), "must be a code without extra spaces"),
	"id":           text(idPattern, "must have 1 to 64 letters, digits, hyphens or dots"),
	"date":         moment("must be a date: YYYY, YYYY-MM or YYYY-MM-DD", "2006", "2006-01", time.DateOnly),
	"dateTime":     moment("must be a date, or a date and time with a time zone", "2006", "2006-01", time.DateOnly, time.RFC3339Nano),
	"instant":      moment("must be a date and time with a time zone", time.RFC3339Nano),
	"time":         moment("must be a time: hh:mm:ss", "15:04:05.999999999"),
	"base64Binary": base64Binary,
	"xhtml":        xhtml,
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9.-]{1,64}$`)

// ValidID reports whether s can be a resource id.
func ValidID(s string) bool { return idPattern.MatchString(s) }

func integer(low int64, message string) func(any) string {
	return func(v any) string {
		n, ok := v.(json.Number)
		i, err := strconv.ParseInt(string(n), 10, 32)
		if !ok || err != nil || i < low {
			return message
		}
		return ""
	}
}

func decimal(v any) string {
	if _, ok := v.(json.Number); !ok {
		return "must be a number"
	}
	return ""
}

func text(pattern *regexp.Regexp, message string) func(any) string {
	return func(v any) string {
		s, ok := v.(string)
		if !ok || !pattern.MatchString(s) {
			return message
		}
		if strings.ContainsFunc(s, func(r rune) bool { return r < ' ' && r != '\t' && r != '\n' && r != '\r' }) {
			return "must not contain control characters"
		}
		return ""
	}
}

func moment(message string, layouts ...string) func(any) string {
	return func(v any) string {
		s, _ := v.(string)
		for _, layout := range layouts {
			// Go accepts a comma before fractions of a second; FHIR does not.
			if t, err := time.Parse(layout, s); err == nil && !strings.Contains(s, ",") && (t.Year() > 0 || layout[0] == '1') {
				return ""
			}
		}
		return message
	}
}

func base64Binary(v any) string {
	s, ok := v.(string)
	if ok && s != "" {
		if _, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), "")); err == nil {
			return ""
		}
	}
	return "must be base64 data"
}
