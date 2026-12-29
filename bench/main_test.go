package main

import (
	"strings"
	"testing"
)

func TestWorse(t *testing.T) {
	before := Result{Requests: []Requests{{Name: "read", P50: 2, CPU: 1}}, PeakMemoryMB: 40, ObservationBytes: 3000}
	if got := worse(before, before); len(got) != 0 {
		t.Errorf("the same result is not worse: %v", got)
	}
	after := Result{Requests: []Requests{{Name: "read", P50: 2.2, CPU: 1.5}}, PeakMemoryMB: 41, ObservationBytes: 3400}
	got := strings.Join(worse(before, after), "\n")
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, "read: engine CPU") || !strings.Contains(got, "Observation") {
		t.Errorf("got:\n%s", got)
	}
}
