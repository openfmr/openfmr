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
