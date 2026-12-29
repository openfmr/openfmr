package server

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/store"
)

// Emergency access is explained in docs/design/0006-emergency-access.md.

const emergencyName = "$emergency-access"

// readEmergency reads the Parameters of the request.
func (r *request) readEmergency() error {
	if r.principal.Caller().OnePatient { // an app for one patient must not reach another
		return errForbidden
	}
	o, err := readObject(r)
	if err != nil {
		return err
	}
	if o["resourceType"] != "Parameters" {
		return badRequest("invalid", "send Parameters, with a reason")
	}
	if issues := fhir.Validate("Parameters", o); len(issues) > 0 {
		return &problem{http.StatusUnprocessableEntity, "invalid", "the resource is not valid", issues}
	}
	e := &store.Emergency{ID: r.action.id}
	seen := map[string]bool{}
	list, _ := o["parameter"].([]any)
	for _, item := range list {
		p, _ := item.(fhir.Object)
		name, _ := p["name"].(string)
		if seen[name] {
			return badRequest("invalid", "send each parameter once")
		}
		seen[name] = true
		switch name {
		case "reason":
			e.Reason, _ = p["valueString"].(string)
			e.Reason = strings.TrimSpace(e.Reason)
		case "identifier":
			i, _ := p["valueIdentifier"].(fhir.Object)
			e.System, _ = i["system"].(string)
			e.Value, _ = i["value"].(string)
			if e.Value == "" {
				return badRequest("required", "identifier needs a valueIdentifier with a value")
			}
		default:
			return badRequest("not-supported", "the parameters are reason and identifier")
		}
	}
	if e.Reason == "" || !store.ReadableText(e.Reason, 500) {
		return badRequest("required", "say why you need this patient, in a valueString named reason, with at most 500 characters")
	}
	if (e.ID == "") != seen["identifier"] {
		return badRequest("invalid", "name the patient either by the id in the address or by an identifier")
	}
	r.emergency = e
	return nil
}

func (s *Server) emergencyAccess(r *request, tx *store.Tx) (*response, error) {
	id, until, err := tx.StartEmergency(r.Context(), r.emergency, r.principal.Issuer, r.principal.Subject, r.principal.ClientID)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrManyPatients) {
		r.form, _ = url.ParseQuery(store.UnknownPatient) // for the audit, which is how the limit counts
	}
	if err != nil {
		return nil, err
	}
	r.action.id, r.form = r.emergency.ID, url.Values{"emergency": {id}}
	body, err := fhir.Marshal(fhir.Object{"resourceType": "Parameters", "parameter": []any{
		fhir.Object{"name": "patient", "valueReference": fhir.Object{"reference": "Patient/" + r.emergency.ID}},
		fhir.Object{"name": "until", "valueInstant": until.UTC().Format(time.RFC3339)},
	}})
	return &response{status: http.StatusOK, body: body}, err
}
