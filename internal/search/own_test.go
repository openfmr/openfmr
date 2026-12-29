package search

import (
	"strings"
	"testing"
)

func TestReadDefinition(t *testing.T) {
	for _, tt := range []struct{ body, types, problem string }{
		{`"code":"x","type":"token","base":["Patient","Group"],"expression":"Patient.active | Group.active"`, "Group Patient", ""},
		{`"code":"gender","type":"token","base":["Patient"],"expression":"Patient.gender"`, "", ""}, // FHIR has it
		{`"code":"_id","type":"token","base":["Patient"],"expression":"Patient.id"`, "", ""},
		{`"code":"x","type":"token","base":["Nonsense"],"expression":"Patient.active"`, "", ""},
		{`"code":"x","type":"token","base":["Patient"],"expression":"Patient.active","status":"retired"`, "", ""},
		{`"code":"x","type":"token","base":["Resource"],"expression":"Resource.language"`, "Resource", "all types"},
		{`"code":"x:y","type":"token","base":["Patient"],"expression":"Patient.active"`, "Patient", "its code"},
		{`"code":"_x","type":"token","base":["Patient"],"expression":"Patient.active"`, "Patient", "its code"},
		{`"code":"x","type":"special","base":["Patient"],"expression":"Patient.active"`, "Patient", "not supported"},
		{`"code":"x","type":"","base":["Patient"],"expression":"Patient.active"`, "Patient", "no valid type"},
		{`"code":"x","type":"token","base":["Patient"]`, "Patient", "no expression"},
		{`"code":"x","type":"token","base":["Patient"],"expression":"Patient.("`, "Patient", "can't be used"},
		{`"code":"x","type":"string","base":["Patient"],"expression":"Patient.name","xpathUsage":"phonetic"`, "Patient", "phonetic"},
	} {
		d := ReadDefinition([]byte(`{"resourceType":"SearchParameter",` + tt.body + `}`))
		if got := strings.Join(d.Types, " "); got != tt.types || (d.Problem == "") != (tt.problem == "") || !strings.Contains(d.Problem, tt.problem) {
			t.Errorf("%s: types %q, problem %q; want %q, %q", tt.body, got, d.Problem, tt.types, tt.problem)
		}
	}
	if d := ReadDefinition([]byte(`{`)); len(d.Types) > 0 {
		t.Error("broken JSON was understood")
	}
}
