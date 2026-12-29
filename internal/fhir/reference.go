package fhir

import "strings"

// LocalPatients returns the ids of patients on this server that o refers to.
// base is the FHIR address of the tenant, so full addresses are recognised too.
func LocalPatients(o Object, base string) []string {
	var ids []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, item := range v {
				walk(item)
			}
		case Object:
			if s, ok := v["reference"].(string); ok {
				s = strings.TrimPrefix(s, base+"/")
				if rest, ok := strings.CutPrefix(s, "Patient/"); ok {
					id, _, _ := strings.Cut(rest, "/_history/")
					ids = append(ids, id)
				}
			}
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(o)
	return ids
}

// ReplaceAddresses calls replace for every address in a resource, and puts what it returns in its
// place. These are the elements that FHIR says a transaction must update: references, and the types
// uri, url, uuid and oid. An address in formatted text is not changed.
func ReplaceAddresses(typ string, o Object, replace func(address string, reference bool) string) {
	d := definitions[typ]
	if d == nil {
		return
	}
	for name, value := range o {
		e := d.elements[name]
		if e == nil {
			continue
		}
		one := func(value any) any {
			switch value := value.(type) {
			case string:
				if typ == "Reference" && name == "reference" {
					return replace(value, true)
				}
				if e.typ == "uri" || e.typ == "url" || e.typ == "uuid" || e.typ == "oid" {
					return replace(value, false)
				}
			case Object:
				inner := e.typ
				if inner == "Resource" {
					inner, _ = value["resourceType"].(string)
				}
				ReplaceAddresses(inner, value, replace)
			}
			return value
		}
		if list, ok := value.([]any); ok {
			for i := range list {
				list[i] = one(list[i])
			}
		} else {
			o[name] = one(value)
		}
	}
}
