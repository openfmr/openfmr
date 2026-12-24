package auth

import (
	"regexp"
	"strings"
)

// Permission is one letter of a SMART on FHIR scope.
type Permission byte

// The SMART version 2 permissions.
const (
	Create Permission = 'c'
	Read   Permission = 'r'
	Update Permission = 'u'
	Delete Permission = 'd'
	Search Permission = 's'
)

var permissionLetters = regexp.MustCompile(`^c?r?u?d?s?$`)

// Can reports whether the token's scopes allow something on a resource type.
//
// It understands system/ and user/ scopes, in SMART version 1 (Patient.read) and
// version 2 (Patient.rs) form. Both give access to the whole tenant.
// Scopes that limit access in ways the server can't enforce yet are ignored, which denies:
// patient/ scopes, and scopes with a filter such as Patient.rs?active=true.
func (p Principal) Can(want Permission, resourceType string) bool {
	for _, scope := range p.Scopes {
		context, rest, _ := strings.Cut(scope, "/")
		typ, access, _ := strings.Cut(rest, ".")
		if context != "system" && context != "user" || typ != resourceType && typ != "*" {
			continue
		}
		switch access {
		case "read":
			access = "rs"
		case "write":
			access = "cud"
		case "*":
			access = "cruds"
		}
		if permissionLetters.MatchString(access) && strings.IndexByte(access, byte(want)) >= 0 {
			return true
		}
	}
	return false
}
