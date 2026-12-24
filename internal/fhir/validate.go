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
	Path    string // such as Patient.name[0].family
	Message string
}

const maxIssues = 20

// Validate checks that a resource uses only known elements, with the right types.
// It does not check profiles or terminology.
func Validate(resourceType string, o Object) []Issue {
	if o["resourceType"] != resourceType {
		return []Issue{{"resourceType", "must be " + resourceType}}
	}
	v := &validator{}
	v.object(resourceType, resourceType, o)
	if len(v.issues) > maxIssues {
		v.issues = v.issues[:maxIssues]
	}
	return v.issues
}

type validator struct{ issues []Issue }

func (v *validator) add(path, message string) {
	if len(v.issues) <= maxIssues {
		v.issues = append(v.issues, Issue{path, message})
	}
}

func (v *validator) object(path, typ string, o Object) {
	if len(o) == 0 {
		v.add(path, "must not be empty")
		return
	}
	elements := definitions[typ]
	names := make([]string, 0, len(o))
	for name := range o {
		names = append(names, name)
	}
	slices.Sort(names) // so that errors come in the same order every time

	for _, name := range names {
		at := path + "." + name
		// "_birthDate" holds the id and extensions of the simple value "birthDate".
		if base, ok := strings.CutPrefix(name, "_"); ok {
			if e, known := elements[base]; known && primitives[e.typ] != nil && base != "resourceType" {
				v.siblings(at, e, o[name], o[base])
				continue
			}
		}
		e, known := elements[name]
		if !known {
			v.add(printable(at), "is not an element the server knows")
			continue
		}
		if !e.repeats {
			v.value(at, e, o[name])
			continue
		}
		list, ok := o[name].([]any)
		if !ok || len(list) == 0 {
			v.add(at, "must be a list with at least one item")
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

	for name, e := range elements {
		if e.required && o[name] == nil && o["_"+name] == nil {
			v.add(path+"."+name, "is required")
		}
	}
	for _, prefix := range choices[typ] {
		var used []string
		for _, name := range names {
			rest, ok := strings.CutPrefix(strings.TrimPrefix(name, "_"), prefix)
			if ok && rest != "" && unicode.IsUpper(rune(rest[0])) && !slices.Contains(used, rest) {
				used = append(used, rest)
			}
		}
		if len(used) > 1 {
			v.add(path+"."+prefix+"[x]", "only one type is allowed")
		}
		if typ == "Extension" && (len(used) > 0) == (o["extension"] != nil) {
			v.add(path, "an extension must have either a value or nested extensions")
		}
	}
}

func (v *validator) value(path string, e element, value any) {
	if check := primitives[e.typ]; check != nil {
		if message := check(value); message != "" {
			v.add(path, message)
		} else if s, _ := value.(string); e.codes != nil && !slices.Contains(e.codes, s) {
			v.add(path, "must be one of: "+strings.Join(e.codes, ", "))
		}
		return
	}
	o, ok := value.(Object)
	switch {
	case !ok:
		v.add(path, "must be an object")
	case e.typ == "Resource":
		if s, ok := o["resourceType"].(string); !ok || s == "" {
			v.add(path+".resourceType", "is required")
		}
		if text, ok := o["text"]; ok {
			v.value(path+".text", element{typ: "Narrative"}, text)
		}
	case e.typ == "Any":
		if len(o) == 0 {
			v.add(path, "must not be empty")
		}
	default:
		v.object(path, e.typ, o)
	}
}

// siblings checks an element such as _birthDate, or a list such as _given.
func (v *validator) siblings(path string, e element, value, base any) {
	if !e.repeats {
		v.value(path, element{typ: "Element"}, value)
		return
	}
	list, ok := value.([]any)
	values, _ := base.([]any)
	if !ok || base != nil && len(list) != len(values) {
		v.add(path, "must be a list as long as the list of values")
		return
	}
	for i, item := range list {
		if item != nil {
			v.value(fmt.Sprintf("%s[%d]", path, i), element{typ: "Element"}, item)
		} else if base == nil {
			v.add(fmt.Sprintf("%s[%d]", path, i), "must not be null")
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
	"oid":          text(regexp.MustCompile(`^urn:oid:[0-2](\.(0|[1-9][0-9]*))+$`), "must be an OID starting with urn:oid:"),
	"uuid":         text(regexp.MustCompile(`^urn:uuid:[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`), "must be a UUID starting with urn:uuid:"),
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
