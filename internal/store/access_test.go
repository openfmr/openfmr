package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/testdb"
)

// Everything that a limited caller may read without belonging to a patient must be harmless.
func TestSharedTypesAreNotAboutPatients(t *testing.T) {
	for _, typ := range shared {
		if !fhir.IsType(typ) {
			t.Errorf("%s is not a type", typ)
		}
		if search.BelongsToPatients(typ) {
			t.Errorf("%s can belong to a patient", typ)
		}
		for _, p := range search.Params(typ) {
			if p.Links && slices.Contains(p.Targets, "Patient") {
				t.Errorf("%s.%s can point to a patient", typ, p.Code)
			}
		}
	}
}

func TestAccessCommands(t *testing.T) {
	s, a, b := open(t)
	ctx := t.Context()
	for _, tenant := range []Tenant{a, b} {
		err := s.InTenant(ctx, tenant, everyone, func(tx *Tx) error {
			for _, id := range []string{"p1", "p2", "only-" + tenant.Slug} {
				if _, _, err := tx.Update(ctx, "Patient", id, Document{Object: fhir.Object{"resourceType": "Patient"}, Values: &search.Values{}}, nil); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	owner := testdb.Connect(t, ownerURL(s))
	k := AccessKey{Tenant: "aa", Issuer: testIssuer, Subject: "u"}
	want := func(want string) {
		t.Helper()
		rule, err := ShowAccess(ctx, owner, k)
		if got := fmt.Sprint(rule.AllPatients, rule.Patients, err); got != want {
			t.Errorf("rule = %s, want %s", got, want)
		}
	}
	works := func(err error) {
		t.Helper()
		if err != nil {
			t.Error(err)
		}
	}
	fails := func(err error, text string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), text) {
			t.Errorf("error = %v, want %q", err, text)
		}
	}

	want("false [] not found")
	fails(RemoveAccess(ctx, owner, k, []string{"p1"}), "has no list")
	want("false [] not found")
	works(AddAccess(ctx, owner, k, []string{"p1", "p1"}))
	want("false [p1] <nil>")
	works(AddAccess(ctx, owner, k, []string{"p1", "p2"}))
	want("false [p1 p2] <nil>")
	works(RemoveAccess(ctx, owner, k, []string{"p1", "p2"}))
	want("false [] <nil>") // still limited
	fails(SetAccess(ctx, owner, k, AccessRule{Patients: []string{"p1", "nobody", "only-bb"}}), "no such patients: nobody, only-bb")
	want("false [] <nil>")
	works(SetAccess(ctx, owner, k, AccessRule{AllPatients: true}))
	want("true [] <nil>")
	fails(AddAccess(ctx, owner, k, []string{"p1"}), "every patient")
	fails(RemoveAccess(ctx, owner, k, []string{"p1"}), "every patient")
	works(SetAccess(ctx, owner, k, AccessRule{Patients: []string{"p2"}}))
	want("false [p2] <nil>")
	fails(SetAccess(ctx, owner, AccessKey{"zz", testIssuer, "u"}, AccessRule{}), "no tenant")
	fails(SetAccess(ctx, owner, AccessKey{"aa", "https://else.example", "u"}, AccessRule{}), "not a login server")
	fails(SetAccess(ctx, owner, AccessKey{"aa", testIssuer, ""}, AccessRule{}), "name the user")
	k.Tenant = "bb"
	want("false [] not found")

	var changes, patients int
	err := s.InTenant(ctx, a, everyone, func(tx *Tx) error {
		return tx.tx.QueryRow(ctx, `SELECT count(DISTINCT audit_id), count(patient_id) FROM audit_event LEFT JOIN audit_patient USING (tenant_id, audit_id, occurred_at)
			WHERE action LIKE 'access-%' AND query = 'user=u issuer=' || $1`, testIssuer).Scan(&changes, &patients)
	})
	if err != nil || changes != 5 || patients != 6 {
		t.Errorf("audit: %d changes and %d patients (%v), want 5 and 6", changes, patients, err)
	}
}

// A caller that nobody has thought about reaches nothing.
func TestZeroCallerReachesNothing(t *testing.T) {
	s, a, _ := open(t)
	err := s.InTenant(t.Context(), a, Caller{}, func(*Tx) error { t.Error("fn ran without access"); return nil })
	if !errors.Is(err, ErrNoAccess) {
		t.Errorf("error = %v, want ErrNoAccess", err)
	}
	none := access{}
	if !none.limited("Observation") || none.all {
		t.Error("the zero value of access is not limited")
	}
}

// A search with several codes reads its results in a second query. A record that moved to
// another patient after the first one must not be in it.
func TestSecondQueryChecksAccess(t *testing.T) {
	s, a, _ := open(t)
	ctx := t.Context()
	var rids []int64
	err := s.InTenant(ctx, a, everyone, func(tx *Tx) error {
		for _, id := range []string{"p1", "p2"} {
			if _, _, err := tx.Update(ctx, "Patient", id, Document{Object: fhir.Object{"resourceType": "Patient"}, Values: &search.Values{}}, nil); err != nil {
				return err
			}
		}
		return tx.tx.QueryRow(ctx, `SELECT array_agg(rid ORDER BY id) FROM resource`).Scan(&rids)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		caller Caller
		want   int
	}{{everyone, 2}, {Caller{AllPatients: true, OnePatient: true, Patient: "p2"}, 1}} {
		err := s.InTenant(ctx, a, tt.caller, func(tx *Tx) error {
			rows, err := tx.fetchRows(ctx, &builder{tx: tx, q: &search.Query{Type: "Patient"}, typ: "Patient"}, rids)
			if err == nil && (len(rows) != tt.want || rows[len(rows)-1].id != "p2") {
				t.Errorf("found %v, want %d", rows, tt.want)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
