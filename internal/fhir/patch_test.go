package fhir

import (
	"errors"
	"strings"
	"testing"
)

func TestPatch(t *testing.T) {
	const record = `{"a":{"b/c":1,"d~":[1,2,3]},"list":[{"x":1.50},{"x":2}],"n":null}`
	for _, tt := range []struct{ patch, want string }{
		{`[{"op":"add","path":"/new","value":{"y":[]}}]`, `{"a":{"b/c":1,"d~":[1,2,3]},"list":[{"x":1.50},{"x":2}],"n":null,"new":{"y":[]}}`},
		{`[{"op":"replace","path":"/a","value":1}]`, `{"a":1,"list":[{"x":1.50},{"x":2}],"n":null}`},
		{`[{"op":"remove","path":"/a/b~1c"},{"op":"remove","path":"/a/d~0/1"}]`, `{"a":{"d~":[1,3]},"list":[{"x":1.50},{"x":2}],"n":null}`},
		{`[{"op":"add","path":"/a/d~0/0","value":0},{"op":"add","path":"/a/d~0/-","value":4}]`, `{"a":{"b/c":1,"d~":[0,1,2,3,4]},"list":[{"x":1.50},{"x":2}],"n":null}`},
		{`[{"op":"move","from":"/list/0","path":"/list/1"}]`, `{"a":{"b/c":1,"d~":[1,2,3]},"list":[{"x":2},{"x":1.50}],"n":null}`},
		{`[{"op":"copy","from":"/list/0","path":"/list/-"},{"op":"replace","path":"/list/2/x","value":9}]`, `{"a":{"b/c":1,"d~":[1,2,3]},"list":[{"x":1.50},{"x":2},{"x":9}],"n":null}`},
		{`[{"op":"test","path":"/list/0/x","value":1.5},{"op":"test","path":"/n","value":null},{"op":"remove","path":"/n"},{"op":"remove","path":"/a"}]`, `{"list":[{"x":1.50},{"x":2}]}`},
		{`[{"op":"test","path":"/list/0/x","value":"1.5"}]`, "test"},
		{`[{"op":"test","path":"/nothing","value":null}]`, "test"},
		{`[{"op":"test","path":"/a/d~0","value":[1,2]}]`, "test"},
		{`[{"op":"remove","path":"/nothing"}]`, "error"},
		{`[{"op":"replace","path":"/nothing","value":1}]`, "error"},
		{`[{"op":"add","path":"/nothing/x","value":1}]`, "error"},
		{`[{"op":"add","path":"/list/3","value":1}]`, "error"},
		{`[{"op":"add","path":"/list/01","value":1}]`, "error"},
		{`[{"op":"remove","path":"/list/-"}]`, "error"},
		{`[{"op":"remove","path":"/list/-1"}]`, "error"},
		{`[{"op":"remove","path":""}]`, "error"},
		{`[{"op":"replace","path":"","value":[]}]`, "error"},
		{`[{"op":"copy","from":"/no","path":"/x"}]`, "error"},
		{`[{"op":"add","path":"/n/x","value":1}]`, "error"},
	} {
		o, err := Parse([]byte(record))
		if err != nil {
			t.Fatal(err)
		}
		p, err := ReadPatch([]byte(tt.patch))
		if err != nil {
			t.Errorf("%s: %v", tt.patch, err)
			continue
		}
		o, err = p.Apply(o)
		got := "error"
		if errors.Is(err, ErrPatchTest) {
			got = "test"
		} else if err == nil {
			b, _ := Marshal(o)
			got = string(b)
		}
		if got != tt.want {
			t.Errorf("%s\n got %s (%v)\nwant %s", tt.patch, got, err, tt.want)
		}
	}
	for _, bad := range []string{``, `{}`, `[]`, `[1]`, `[{"op":"secret","path":"/a"}]`, `[{"op":"add","path":"/a"}]`, `[{"op":"add","path":"a","value":1}]`, `[{"op":"remove"}]`,
		`[{"op":"copy","path":"/a"}]`, `[{"op":"move","from":"/a","path":"/a/b"}]`, "[" + strings.Repeat(`{"op":"remove","path":"/a"},`, 1000) + `{"op":"remove","path":"/a"}]`} {
		if _, err := ReadPatch([]byte(bad)); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%.60s: %v", bad, err)
		}
	}
	// Each step doubles the record.
	bomb, _ := ReadPatch([]byte("[" + strings.Repeat(`{"op":"copy","from":"/a","path":"/a/-"},`, 99) + `{"op":"copy","from":"/a","path":"/a/-"}]`))
	if _, err := bomb.Apply(Object{"a": []any{"x"}}); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("a growing patch: %v", err)
	}
}
