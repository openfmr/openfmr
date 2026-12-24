package server

import (
	"net/http"

	"github.com/openfmr/openfmr/internal/fhir"
)

// metadata says what the server can do. FHIR makes this public, so it must not
// reveal whether the tenant exists.
func (s *Server) metadata(r *request) *response {
	if !wantsJSON(r) {
		return problemResponse(errOnlyJSON)
	}
	interactions := []any{}
	for _, code := range []string{"create", "read", "vread", "update", "delete", "history-instance"} {
		interactions = append(interactions, fhir.Object{"code": code})
	}
	body, err := fhir.Marshal(fhir.Object{
		"resourceType": "CapabilityStatement",
		"status":       "active",
		"experimental": true,
		"date":         "2026-12-24",
		"kind":         "instance",
		"fhirVersion":  "4.0.1",
		"format":       []any{"json"},
		"software":     fhir.Object{"name": "OpenFMR", "version": s.version},
		"implementation": fhir.Object{
			"description": "OpenFMR FHIR server",
			"url":         r.base,
		},
		"rest": []any{fhir.Object{
			"mode": "server",
			"security": fhir.Object{
				"description": "OAuth 2.0 bearer tokens from an OpenID Connect provider, with SMART on FHIR system/ or user/ scopes.",
			},
			"resource": []any{fhir.Object{
				"type":              "Patient",
				"interaction":       interactions,
				"versioning":        "versioned-update",
				"readHistory":       true,
				"updateCreate":      true,
				"conditionalCreate": false,
				"conditionalRead":   "not-match",
				"conditionalUpdate": false,
				"conditionalDelete": "not-supported",
				"referencePolicy":   []any{"literal", "enforced"},
			}},
		}},
	})
	if err != nil {
		return problemResponse(errInternal)
	}
	return &response{status: http.StatusOK, body: body}
}
