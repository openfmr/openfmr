package search

import (
	"slices"
	"time"

	"github.com/openfmr/openfmr/internal/fhir"
)

// Kinds of [Tie].
const (
	TieOrganization = "organization" // of the patient
	TieVisit        = "visit"        // an Encounter
	TieCareTeam     = "care-team"
)

// Tie says that a record ties its patient to an organisation or place. Teams get their patients
// from ties. See docs/design/0004-access-by-team.md.
type Tie struct {
	Kind, Target string // such as "visit" and "Location/ward-3"

	Over bool      // it has ended, whatever End says
	End  time.Time // zero means that the record does not say when
}

// ties reads the ties of the three types of records that have some. They must only depend on
// the record, and must say too little rather than too much: they let people see patients.
func (x *extractor) ties(resourceType string, o fhir.Object) {
	v := x.values
	add := func(l Tie, reference any, types ...string) {
		ref, _ := reference.(fhir.Object)
		r, ok := parseReference(str(ref["reference"]), x.base)
		if !ok || !slices.Contains(types, r.Type) {
			return
		}
		l.Target = r.Type + "/" + r.ID
		i := slices.IndexFunc(v.Ties, func(o Tie) bool { return o.Kind == l.Kind && o.Target == l.Target })
		if i < 0 {
			v.Ties = append(v.Ties, l)
		} else if v.Ties[i].before(l) { // such as a patient who came back to the same ward
			v.Ties[i] = l
		}
	}
	status := str(o["status"])
	switch resourceType {
	case "Patient":
		add(Tie{Kind: TieOrganization}, o["managingOrganization"], "Organization")
	case "Encounter":
		visit := Tie{Kind: TieVisit}
		switch status {
		case "planned", "arrived", "triaged", "in-progress", "onleave":
		case "cancelled", "entered-in-error":
			v.NoTies = true
			return
		default:
			visit.Over, visit.End = true, x.end(o["period"])
		}
		add(visit, o["serviceProvider"], "Organization")
		list, _ := o["location"].([]any)
		for _, item := range list {
			place, _ := item.(fhir.Object)
			l := visit
			// A long stay lists all wards, also those that the patient has left.
			if end := x.end(place["period"]); !end.IsZero() && (l.End.IsZero() || end.Before(l.End)) {
				l.End = end
			}
			l.Over = l.Over || place["status"] == "completed"
			add(l, place["location"], "Location")
		}
	case "CareTeam":
		l := Tie{Kind: TieCareTeam, End: x.end(o["period"])}
		switch status {
		case "active":
		case "entered-in-error":
			v.NoTies = true
			return
		case "proposed", "": // nobody has said that it works
			return
		default:
			l.Over = true
		}
		list, _ := o["managingOrganization"].([]any)
		for _, organization := range list {
			add(l, organization, "Organization")
		}
		list, _ = o["participant"].([]any)
		for _, item := range list {
			p, _ := item.(fhir.Object)
			l := l
			if end := x.end(p["period"]); !end.IsZero() && (l.End.IsZero() || end.Before(l.End)) {
				l.End = end
			}
			add(l, p["member"], "Organization")
		}
	}
}

// before reports whether l ends before o does.
func (l Tie) before(o Tie) bool {
	switch {
	case l.Over != o.Over:
		return l.Over
	case l.End.IsZero() || o.End.IsZero():
		return !l.End.IsZero()
	}
	return l.End.Before(o.End)
}

// end returns the end of a Period, or zero.
func (x *extractor) end(period any) time.Time {
	o, _ := period.(fhir.Object)
	r, err := ParseTime(str(o["end"]), x.zone)
	if err != nil {
		return time.Time{}
	}
	return r.High
}
