package fhir

import (
	"fmt"
	"strings"
	"testing"
)

// even has all even numbers as codes, and counts how often it is asked.
type even struct {
	Library
	asked, codes int
}

func (e *even) CodeSystem(url string) (*CodeSystem, error) {
	if url != "http://even" {
		return nil, nil
	}
	return (&CodeSystem{complete: true}).With(e), nil
}

func (e *even) Have(codes []string) (map[string]bool, error) {
	e.asked++
	e.codes += len(codes)
	found := map[string]bool{}
	for _, c := range codes {
		found[c] = strings.HasSuffix(c, "0")
	}
	return found, nil
}

func (e *even) Under(string, string) (bool, error) { return false, nil }

// All codes of a resource are looked up with one question.
func TestCodesAreLookedUpTogether(t *testing.T) {
	var codings []string
	for i := range 3000 {
		codings = append(codings, fmt.Sprintf(`{"system":"http://even","code":"%d"},{"system":"http://other","code":"%d"}`, i%1000, i))
	}
	o, err := Parse([]byte(`{"resourceType":"Condition","subject":{"display":"x"},"code":{"coding":[` + strings.Join(codings, ",") + `]},
		"contained":[{"resourceType":"Condition","subject":{"display":"x"},"code":{"coding":[{"system":"http://even","code":"7001"}]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	e := &even{}
	found, err := CheckProfiles(o, nil, e, nil)
	if err != nil || e.asked != 1 || e.codes != 1001 {
		t.Errorf("asked %d times about %d codes: %v", e.asked, e.codes, err)
	}
	for _, f := range found {
		if f.Code != UnknownCode || f.Level != Broken {
			t.Fatalf("found %+v", f)
		}
	}
	if len(found) == 0 {
		t.Error("no wrong codes were found")
	}
}
