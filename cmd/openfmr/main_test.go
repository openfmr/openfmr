package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr error
		wantOut string
		wantMsg string
	}{
		{"no command", nil, errUsage, "", "Usage:"},
		{"unknown command", []string{"nope"}, errUsage, "", `unknown command "nope"`},
		{"help", []string{"help"}, nil, "Usage:", ""},
		{"version", []string{"version"}, nil, version(), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			err := run(t.Context(), tt.args, &out, &errOut)
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("error = %v, want %v", err, tt.wantErr)
			}
			if !strings.Contains(out.String(), tt.wantOut) || !strings.Contains(errOut.String(), tt.wantMsg) {
				t.Errorf("out = %q, errOut = %q", out.String(), errOut.String())
			}
		})
	}
}
