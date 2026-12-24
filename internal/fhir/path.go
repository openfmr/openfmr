package fhir

import "strings"

// Typed is a value from a resource together with its FHIR type.
type Typed struct {
	Type  string // such as HumanName or dateTime
	Value any
}

// Find returns the values at a path such as "component.code" in a valid resource.
// Lists are followed item by item. A step can be limited, as in "telecom[system=phone]".
func Find(resourceType string, o Object, path string) []Typed {
	found := []Typed{{resourceType, o}}
	for _, step := range strings.Split(path, ".") {
		name, filter, _ := strings.Cut(strings.TrimSuffix(step, "]"), "[")
		key, want, _ := strings.Cut(filter, "=")
		var next []Typed
		for _, t := range found {
			parent, _ := t.Value.(Object)
			value, ok := parent[name]
			if !ok {
				continue
			}
			items, isList := value.([]any)
			if !isList {
				items = []any{value}
			}
			for _, item := range items {
				if child, _ := item.(Object); item == nil || filter != "" && child[key] != want {
					continue
				}
				next = append(next, Typed{definitions[t.Type].elements[name].typ, item})
			}
		}
		found = next
	}
	return found
}

// HasPath reports whether every step of a path is a known element.
func HasPath(resourceType, path string) bool {
	typ := resourceType
	for _, step := range strings.Split(path, ".") {
		name, _, _ := strings.Cut(step, "[")
		if definitions[typ] == nil || definitions[typ].elements[name] == nil {
			return false
		}
		typ = definitions[typ].elements[name].typ
	}
	return true
}
