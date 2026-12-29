package store

import (
	"slices"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	sorted := []string{"1.0.0-ballot", "1.0.0", "1.0.1", "1.9.0", "1.10.0", "4.0", "4.0.1"}
	if got := slices.SortedFunc(slices.Values([]string{"4.0.1", "1.10.0", "1.0.0", "4.0", "1.9.0", "1.0.1", "1.0.0-ballot"}), compareVersions); !slices.Equal(got, sorted) {
		t.Errorf("got %v, want %v", got, sorted)
	}
}
