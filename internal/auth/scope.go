package auth

import (
	"regexp"
	"slices"
	"strings"

	"github.com/openfmr/openfmr/internal/store"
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

// Can reports whether the token's scopes allow something on a resource type. Which patients'
// records it covers is a separate question; see [Principal.Caller].
//
// It understands system/, user/ and patient/ scopes, in SMART version 1 (Patient.read) and
// version 2 (Patient.rs) form. Scopes that limit access in ways the server can't enforce yet are
// ignored, which denies: those with a filter, such as Patient.rs?active=true.
func (p Principal) Can(want Permission, resourceType string) bool {
	if p.has("patient") && p.Patient == "" {
		return false // the token should be limited to one patient, but doesn't say which
	}
	for _, scope := range p.Scopes {
		context, rest, _ := strings.Cut(scope, "/")
		typ, access, _ := strings.Cut(rest, ".")
		if context != "system" && context != "user" && context != "patient" || typ != resourceType && typ != "*" {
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

// Caller says whose records the caller may reach. One answer covers the whole request, and the
// narrowest scope in the token decides it. So a token with any patient/ scope only ever reaches
// that patient, even if it has user/ or system/ scopes too.
func (p Principal) Caller() store.Caller {
	return store.Caller{
		Issuer: p.Issuer, Subject: p.Subject,
		AllPatients: p.AllPatients || !p.has("user"),
		OnePatient:  p.has("patient"), Patient: p.Patient,
		Teams: p.Teams,
	}
}

// has reports whether the token has a scope that starts with, for example, "patient/".
func (p Principal) has(context string) bool {
	return slices.ContainsFunc(p.Scopes, func(s string) bool { return strings.HasPrefix(s, context+"/") })
}
