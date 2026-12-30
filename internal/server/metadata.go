package server

import (
	"errors"
	"net/http"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/store"
)

// metadata says what the server can do. FHIR makes this public, so it must not
// reveal whether the tenant exists.
func (s *Server) metadata(r *request) *response {
	if _, ok := r.wants(); !ok {
		return problemResponse(errFormat)
	}
	set, profiles, follows := s.ofTenant(r)
	interactions := []any{}
	for _, code := range []string{"create", "read", "vread", "update", "patch", "delete", "history-instance", "history-type", "search-type"} {
		interactions = append(interactions, fhir.Object{"code": code})
	}
	resources := []any{}
	links, backLinks := map[string][]any{}, map[string][]any{}
	for _, typ := range fhir.Types {
		for _, p := range set.Params(typ) {
			if !p.Links || p.NotReady {
				continue
			}
			link := typ + ":" + p.Code
			links[typ] = append(links[typ], link)
			for _, target := range p.Targets {
				backLinks[target] = append(backLinks[target], link)
			}
		}
	}
	for _, typ := range fhir.Types {
		params := []any{
			fhir.Object{"name": "_id", "type": "token"},
			fhir.Object{"name": "_lastUpdated", "type": "date"},
		}
		for _, p := range set.Params(typ) {
			if !p.NotReady {
				params = append(params, fhir.Object{"name": p.Code, "type": string(p.Kind)})
			}
		}
		resource := fhir.Object{
			"type":              typ,
			"interaction":       interactions,
			"versioning":        "versioned-update",
			"readHistory":       true,
			"updateCreate":      true,
			"conditionalCreate": true,
			"conditionalRead":   "not-match",
			"conditionalUpdate": true,
			"conditionalDelete": "single",
			"referencePolicy":   []any{"literal"},
			"searchParam":       params,
			"operation": []any{fhir.Object{
				"name":          "validate",
				"definition":    "http://hl7.org/fhir/OperationDefinition/Resource-validate",
				"documentation": "Checks against the base FHIR R4 definitions and the profiles in the packages of the organisation. The parameter mode is not supported yet.",
			}},
		}
		if len(profiles[typ]) > 0 {
			resource["supportedProfile"] = profiles[typ]
		}
		if len(links[typ]) > 0 {
			resource["searchInclude"] = links[typ]
		}
		if len(backLinks[typ]) > 0 {
			resource["searchRevInclude"] = backLinks[typ]
		}
		if typ == "Patient" {
			resource["documentation"] = "POST Patient/[id]/$emergency-access lets a user whose team may do so reach one more patient for some hours, for a reason. FHIR has no definition for it."
			resource["operation"] = append(resource["operation"].([]any), fhir.Object{
				"name": "everything", "definition": "http://hl7.org/fhir/OperationDefinition/Patient-everything",
				"documentation": "Supports _type, _since, start, end and _count.",
			}, fhir.Object{
				"name": "export", "definition": "http://hl7.org/fhir/uv/bulkdata/OperationDefinition/patient-export",
			})
		}
		resources = append(resources, resource)
	}
	statement := fhir.Object{
		"resourceType": "CapabilityStatement",
		"status":       "active",
		"experimental": true,
		"date":         "2026-12-29",
		"kind":         "instance",
		"fhirVersion":  "4.0.1",
		"format":       []any{"json", "xml"},
		"patchFormat":  []any{"application/json-patch+json"},
		"software":     fhir.Object{"name": "OpenFMR", "version": s.version},
		"implementation": fhir.Object{
			"description": "OpenFMR FHIR server",
			"url":         r.base,
		},
		"rest": []any{fhir.Object{
			"mode": "server",
			"security": fhir.Object{
				"description": "OAuth 2.0 bearer tokens from an OpenID Connect provider, with SMART on FHIR system/, user/ or patient/ scopes.",
			},
			"resource":    resources,
			"interaction": []any{fhir.Object{"code": "transaction"}, fhir.Object{"code": "batch"}},
			"operation": []any{fhir.Object{
				"name": "export", "definition": "http://hl7.org/fhir/uv/bulkdata/OperationDefinition/export",
				"documentation": "Supports _type, _since and _outputFormat. The files can be saved again with POST [base]/$import, for which FHIR has no definition.",
			}},
		}},
	}
	if len(follows) > 0 {
		statement["instantiates"] = follows
	}
	body, err := fhir.Marshal(statement)
	if err != nil {
		return problemResponse(errInternal)
	}
	return &response{status: http.StatusOK, body: body}
}

// ofTenant returns the search parameters and, by type, the profiles that the tenant has from packages,
// and the definitions of a server that it follows. They are for callers with a valid token, and for
// everybody if the tenant wants that. Others get the same answer for each tenant, and for none.
func (s *Server) ofTenant(r *request) (set *search.Set, profiles map[string][]any, follows []any) {
	p, err := s.auth.Authenticate(r.Context(), r.PathValue("tenant"), r.Header.Get("Authorization"))
	tenant := p.Tenant
	if err != nil {
		tenant, err = s.store.PublicTenant(r.Context(), r.PathValue("tenant"))
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, nil
		}
	}
	if err == nil {
		err = s.store.InTenant(r.Context(), tenant, store.Caller{AllPatients: true}, func(tx *store.Tx) error {
			set = tx.SearchSet()
			list, err := tx.Profiles(r.Context())
			if err != nil {
				return err
			}
			claims, err := tx.Follows(r.Context())
			if err != nil {
				return err
			}
			for _, one := range claims {
				follows = append(follows, one)
			}
			profiles = map[string][]any{}
			for _, one := range list {
				profiles[one.Type] = append(profiles[one.Type], one.URL)
			}
			return nil
		})
	}
	if err != nil {
		s.log.Error("could not read what is special about the tenant", "request", r.id, "error", err)
	}
	return set, profiles, follows
}
