package store

import (
	"bytes"
	"context"
	"testing"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/testdb"
)

// Versions saved with an old compression dictionary stay readable after a new one is added.
func TestOldDictionariesKeepWorking(t *testing.T) {
	s, a, _ := open(t)
	save := func(s *Store, active bool) (r Record) {
		t.Helper()
		err := s.InTenant(t.Context(), a, everyone, func(tx *Tx) (err error) {
			r, _, err = tx.Update(t.Context(), "Patient", "p", Document{
				Object: fhir.Object{"resourceType": "Patient", "active": active}, Values: &search.Values{},
			}, nil)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := save(s, true)

	admin := testdb.Connect(t, ownerURL(s))
	if _, err := admin.Exec(t.Context(), `INSERT INTO compression_dict (method, data) VALUES ('deflate', 'something else')`); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(t.Context(), s.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	second := save(restarted, false)

	err = restarted.InTenant(t.Context(), a, everyone, func(tx *Tx) error {
		var dicts int
		if err := tx.tx.QueryRow(t.Context(), `SELECT count(DISTINCT dict_id) FROM resource_version`).Scan(&dicts); err != nil {
			return err
		}
		if dicts != 2 {
			t.Errorf("dictionaries used = %d, want 2", dicts)
		}
		for _, want := range []Record{first, second} {
			got, err := tx.ReadVersion(t.Context(), "Patient", "p", want.Version)
			if err != nil || !bytes.Equal(got.Content, want.Content) {
				t.Errorf("version %d = %s (%v), want %s", want.Version, got.Content, err, want.Content)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A real dictionary should make a typical patient much smaller.
func TestCompressionIsWorthIt(t *testing.T) {
	s, a, _ := open(t)
	content := []byte(`{"active":true,"birthDate":"1984-07-19","gender":"female","id":"01a2a669-9837-74c8-9150-ace8d56a07b7","identifier":[{"system":"https://hospital.example/mrn","value":"MRN-88213"}],"meta":{"lastUpdated":"2026-12-24T10:00:00.000Z","versionId":"1"},"name":[{"family":"Gurung","given":["Maya"],"use":"official"}],"resourceType":"Patient","telecom":[{"system":"phone","use":"mobile","value":"5550100"}]}`)
	err := s.InTenant(context.Background(), a, everyone, func(tx *Tx) error {
		c, err := tx.codecs.newest(t.Context(), tx.tx)
		if err != nil {
			return err
		}
		small, err := c.compress(content)
		if err != nil {
			return err
		}
		if len(small)*2 > len(content) {
			t.Errorf("%d bytes became %d", len(content), len(small))
		}
		t.Logf("%d bytes became %d", len(content), len(small))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
