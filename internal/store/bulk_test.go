package store

import (
	"testing"
	"time"
)

// A change that is still being saved already has its time, but an export can't see it yet. So the
// export must say that it ends before that time, or the next one would miss the change.
func TestExportTimeIsBeforeRunningChanges(t *testing.T) {
	s, a, b := open(t)
	ctx := t.Context()
	err := s.InTenant(ctx, a, everyone, func(*Tx) error {
		saved := now()
		time.Sleep(1500 * time.Millisecond)
		return s.InTenant(ctx, b, everyone, func(tx *Tx) error {
			asOf, err := tx.clock(ctx)
			// Without the margin for clocks that differ, which would hide a mistake here.
			if at := asOf.Add(5 * time.Second); at.After(saved) || saved.Sub(at) > 5*time.Second { // a slow computer makes it earlier
				t.Errorf("the export ends at %v, but a change of %v is still being saved", at, saved)
			}
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}
