package search

import (
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openfmr/openfmr/internal/fhir"
)

const base = "https://x.example/a/fhir"

func TestParameters(t *testing.T) {
	total := 0
	composites := map[string]bool{}
	for _, typ := range fhir.Types {
		seen := map[string]bool{}
		promoted := map[Promoted]int{}
		for _, p := range Params(typ) {
			total++
			if seen[p.Code] {
				t.Errorf("%s.%s is listed twice", typ, p.Code)
			}
			seen[p.Code] = true
			promoted[p.Promoted]++
			for _, code := range p.Expands {
				if Find(typ, code) == nil {
					t.Errorf("%s.%s expands to unknown %s", typ, p.Code, code)
				}
			}
			if (p.Kind == Composite) != (len(p.Parts) > 0) {
				t.Errorf("%s.%s has %d lists of parts", typ, p.Code, len(p.Parts))
			}
			if p.Element != "" {
				composites[typ+"."+p.Element] = true
				if !slices.Contains([]Kind{Token, Quantity, Numeric, Reference}, p.Kind) || p.Promoted != "" {
					t.Errorf("%s.%s: its table has no element number", typ, p.Code)
				}
				for _, path := range strings.Split(p.expression.String(), " | ") { // others would be lost
					if !strings.Contains(path, typ+"."+p.Element+".") {
						t.Errorf("%s.%s also has values outside %s: %s", typ, p.Code, p.Element, path)
					}
				}
			}
			if !slices.Contains([]Kind{Token, String, Date, Numeric, Quantity, Reference, URI, Composite}, p.Kind) {
				t.Errorf("%s.%s has unknown kind %s", typ, p.Code, p.Kind)
			}
		}
		if promoted[CodeColumn] > 1 || promoted[DateColumn] > 1 || promoted[ValueColumn] > 1 {
			t.Errorf("%s: a column has two parameters: %v", typ, promoted)
		}
	}
	t.Logf("%d parameters", total)
	for _, want := range []string{"Observation.component", "DocumentReference.relatesTo", "Group.characteristic", "MolecularSequence.variant", "ValueSet.useContext"} {
		if !composites[want] {
			t.Errorf("no parameter is numbered by %s", want)
		}
	}
	// A date column holds one value, so a second one would be lost.
	for typ, code := range mainDates {
		p := Find(typ, code)
		if p == nil {
			t.Errorf("there is no %s.%s", typ, code)
			continue
		}
		path := p.expression.String()
		path, _, _ = strings.Cut(strings.TrimPrefix(path, "("), " as ")
		if !fhir.SingleValue(path) {
			t.Errorf("%s.%s can have several values: %s", typ, code, path)
		}
	}
	for typ, want := range map[string]Promoted{"Encounter.patient": PatientColumn, "Encounter.subject": PatientColumn, "Appointment.patient": "", "Contract.patient": "", "Coverage.patient": PatientColumn, "Condition.code": CodeColumn} {
		name, code, _ := strings.Cut(typ, ".")
		if got := Find(name, code).Promoted; got != want {
			t.Errorf("%s is kept in column %q, want %q", typ, got, want)
		}
	}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"  José   GARCÍA ": "jose garcia",
		"Müller":           "muller",
		"Straße":           "strasse",
		"Ångström":         "angstrom",
		"Αθήνα":            "αθηνα",
		"सीता":             "सीता", // Devanagari vowels are kept
		"சீதா":             "சீதா",
		"محمد":             "محمد",
		"山田":               "山田",
		"":                 "",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
	if Normalize("सीता") == Normalize("सता") {
		t.Error("two different Devanagari names became the same")
	}
}

func TestParseTime(t *testing.T) {
	kathmandu, err := time.LoadLocation("Asia/Kathmandu")
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"2026":                      "2025-12-31T18:15:00Z 2026-12-31T18:14:59.999999Z",
		"2024-02":                   "2024-01-31T18:15:00Z 2024-02-29T18:14:59.999999Z",
		"2026-03-15":                "2026-03-14T18:15:00Z 2026-03-15T18:14:59.999999Z",
		"2026-03-15T10:00":          "2026-03-15T04:15:00Z 2026-03-15T04:15:59.999999Z",
		"2026-03-15T10:00Z":         "2026-03-15T10:00:00Z 2026-03-15T10:00:59.999999Z",
		"2026-03-15T10:00:00Z":      "2026-03-15T10:00:00Z 2026-03-15T10:00:00.999999Z",
		"2026-03-15T10:00:00+05:45": "2026-03-15T04:15:00Z 2026-03-15T04:15:00.999999Z",
		"2026-03-15T10:00:00.25Z":   "2026-03-15T10:00:00.25Z 2026-03-15T10:00:00.259999Z",
	} {
		r, err := ParseTime(in, kathmandu)
		got := r.Low.Format(time.RFC3339Nano) + " " + r.High.Format(time.RFC3339Nano)
		if err != nil || got != want {
			t.Errorf("%s = %s (%v), want %s", in, got, err, want)
		}
	}
	for _, in := range []string{"", "26", "2026-13", "2026-02-30", "2026-1-1", "2026-01-01T", "2026-01-01T25:00:00Z", "yesterday", "2026-01-01T10:00:00,5Z", "0000"} {
		if _, err := ParseTime(in, time.UTC); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}

func TestNumberPrecision(t *testing.T) {
	for in, want := range map[string]string{
		"5.4":   "535e-2 545e-2",
		"5.40":  "5395e-3 5405e-3",
		"100":   "995e-1 1005e-1",
		"-2":    "-25e-1 -15e-1",
		"5.4e2": "535e0 545e0",
	} {
		n, err := ParseNumber(in)
		low, high := n.around(5)
		if err != nil || low.String()+" "+high.String() != want {
			t.Errorf("%s = %s %s (%v), want %s", in, low, high, err, want)
		}
	}
	n, _ := ParseNumber("-50")
	if low, high := n.around(0); low.Float() != -55 || high.Float() != -45 {
		t.Errorf("-50 ± 10%% = %v to %v", low.Float(), high.Float())
	}
	for _, in := range []string{"", ".", "5.", ".5", "1e999", "0x10", "NaN", "1 ", strings.Repeat("1", 70)} {
		if _, err := ParseNumber(in); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	for query, param := range map[string]string{
		"nmae=x":                             "nmae",
		"name=":                              "name",
		"name=a,,b":                          "name",
		"name:text=x":                        "name:text",
		"birthdate=soon":                     "birthdate",
		"identifier=a|b|c":                   "identifier",
		"identifier=|":                       "identifier",
		"active:missing=maybe":               "active:missing",
		"_count=-1":                          "_count",
		"_count=1&_count=2":                  "_count",
		"_sort=name":                         "_sort",
		"_sort=date":                         "_sort",
		"_include=Patient:name":              "_include",
		"_cursor=%25":                        "_cursor",
		"general-practitioner.nothing=x":     "general-practitioner.nothing",
		"_has:Observation:patient:nothing=x": "_has:Observation:patient:nothing",
		"organization:Practitioner=x":        "organization:Practitioner",
		"name=" + strings.Repeat("x", 300):   "name",
		"email=" + strings.Repeat("x", 1001): "email",
		"_summary=text":                      "_summary",
	} {
		form, err := url.ParseQuery(query)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Parse("Patient", form, base, time.UTC, time.Now())
		e, _ := err.(*Error)
		if e == nil || e.Param != param {
			t.Errorf("%.40s: error = %v, want one about %s", query, err, param)
		}
	}
}

// A request may hold very many conditions, so reading must stop at the limit.
func TestParseStopsAtLimit(t *testing.T) {
	form := url.Values{"_has:Observation:patient:date": append(slices.Repeat([]string{"2026"}, maxClauses), "not a date")}
	_, err := Parse("Patient", form, base, time.UTC, time.Now())
	if err == nil || !strings.Contains(err.Error(), "at most") {
		t.Errorf("error = %v, want one about the limit", err)
	}
}

// The subject of an Observation can also be a Group, a Device or a Location, which no Encounter's patient is.
func TestParseLeavesOutTypesThatDoNotFit(t *testing.T) {
	q, err := Parse("Observation", url.Values{"subject._has:Encounter:patient:status": {"finished"}}, base, time.UTC, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if to := q.Clauses[0].Link.To; len(to) != 1 || to[0].Type != "Patient" {
		t.Errorf("follows %v, want only Patient", to)
	}
}

func TestParseEscapes(t *testing.T) {
	q, err := Parse("Patient", url.Values{"identifier": {`http://x|a\,b\|c\\,d`}}, base, time.UTC, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	v := q.Clauses[0].Values
	if len(v) != 2 || v[0].Code != `a,b|c\` || *v[0].System != "http://x" || v[1].Code != "d" || v[1].System != nil {
		t.Errorf("values = %+v", v)
	}
}

func TestExtract(t *testing.T) {
	o, err := fhir.Parse([]byte(`{"resourceType":"Observation","status":"final",
		"code":{"coding":[{"system":"http://loinc.org","code":"1"},{"system":"http://loinc.org","code":"1"},{"code":"L1"},{"system":"x"}]},
		"subject":{"reference":"` + base + `/Patient/p1/_history/2"},
		"performer":[{"reference":"https://other.example/Practitioner/1"},{"reference":"#in"},{"reference":"Organization/o"}],
		"effectivePeriod":{"start":"2026-01-01"},
		"valueQuantity":{"value":5.0,"comparator":"<","unit":"mg per dL","code":"mg/dL"},
		"component":[{"code":{"coding":[{"code":"C1"}]}},{"code":{"coding":[{"code":"C2"}]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	v, issues := Extract("Observation", o, base, time.UTC)
	if len(issues) > 0 {
		t.Fatal(issues)
	}
	if v.Patient != "p1" || len(v.Codes) != 2 || v.Codes[1].Code != "L1" {
		t.Errorf("patient %q, codes %v", v.Patient, v.Codes)
	}
	if v.When == nil || v.When.Low.IsZero() || !v.When.High.IsZero() {
		t.Errorf("date = %v, want no end", v.When)
	}
	if v.Amount == nil || v.Amount.Low != nil || v.Amount.High.String() != "50e-1" || len(v.Quantities) != 2 {
		t.Errorf("amount = %+v, quantities = %v", v.Amount, v.Quantities)
	}
	want := []ReferenceValue{{"performer", "", "", "https://other.example/Practitioner/1", 0}, {"performer", "Organization", "o", "", 0}}
	if !slices.Equal(v.References, want) {
		t.Errorf("references = %v", v.References)
	}
	if !slices.Contains(v.Tokens, TokenValue{"component-code", "", "C2", 2}) || !slices.Contains(v.Tokens, TokenValue{"status", "http://hl7.org/fhir/observation-status", "final", 0}) {
		t.Errorf("tokens = %v", v.Tokens)
	}
}

// If a parameter that says whose record it is were missing, limited callers could see too much.
func TestEveryPatientParameterIsKnown(t *testing.T) {
	n := 0
	for line := range strings.Lines(parametersText) {
		f := strings.Split(strings.TrimSpace(line), "\t")
		if f[0] != "@patient" || f[1] == "Patient" || !fhir.IsType(f[1]) {
			continue
		}
		if n++; len(compartment[f[1]]) != len(strings.Split(f[2], "|")) {
			t.Errorf("%s: not all of %s are known", f[1], f[2])
		}
	}
	if n < 60 {
		t.Errorf("only %d types", n)
	}
}
