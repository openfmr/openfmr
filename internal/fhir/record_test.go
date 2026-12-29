package fhir

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// The experiment behind docs/design/0003-record-model.md. It compares three ways to hold a record:
//
//	map     Parse as it is: encoding/json tokens into map[string]any
//	fastmap the reader below, into map[string]any
//	typed   the reader below, into typed values
//
// Nothing outside this file uses the typed form.

type kind uint8

const (
	null kind = iota
	boolean
	numeric
	str
	array
	object
)

// typed is one JSON value. Members of an object stay in the order they were sent.
type typed struct {
	kind    kind
	text    string // of a string, number or boolean
	members []member
}

type member struct {
	name  string // empty in a list
	value typed
}

func (t *typed) get(name string) *typed {
	for i := range t.members {
		if t.members[i].name == name {
			return &t.members[i].value
		}
	}
	return nil
}

type reader struct {
	s string
	i int
}

var errJSON = errors.New("not valid JSON")

func (r *reader) space() byte {
	for r.i < len(r.s) {
		switch c := r.s[r.i]; c {
		case ' ', '\t', '\n', '\r':
			r.i++
		default:
			return c
		}
	}
	return 0
}

func (r *reader) string() (string, error) {
	r.i++
	start := r.i
	for r.i < len(r.s) {
		switch c := r.s[r.i]; {
		case c == '"':
			r.i++
			return r.s[start : r.i-1], nil
		case c == '\\': // rare, so left to the standard library
			end := r.i
			for end < len(r.s) && r.s[end] != '"' {
				if r.s[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(r.s) {
				return "", errJSON
			}
			var s string
			err := json.Unmarshal([]byte(r.s[start-1:end+1]), &s)
			r.i = end + 1
			if strings.ContainsRune(s, 0) {
				return "", errNUL
			}
			return s, err
		case c < ' ':
			return "", errJSON
		}
		r.i++
	}
	return "", errJSON
}

func (r *reader) word() (string, kind, error) {
	start := r.i
	for r.i < len(r.s) && !strings.ContainsRune(" \t\r\n,]}:", rune(r.s[r.i])) {
		r.i++
	}
	w := r.s[start:r.i]
	switch w {
	case "null":
		return w, null, nil
	case "true", "false":
		return w, boolean, nil
	}
	if !json.Valid([]byte(w)) || w[0] == '"' || w[0] == '{' || w[0] == '[' {
		return "", 0, errJSON
	}
	return w, numeric, checkNumber(w)
}

func (r *reader) typed(depth int) (t typed, err error) {
	if depth > maxDepth {
		return t, errJSON
	}
	switch r.space() {
	case '"':
		t.kind = str
		t.text, err = r.string()
		return t, err
	case '{', '[':
		closing := byte(']')
		t.kind = array
		if r.s[r.i] == '{' {
			t.kind, closing = object, '}'
		}
		r.i++
		for first := true; ; first = false {
			c := r.space()
			if c == closing && first {
				r.i++
				return t, nil
			}
			var m member
			if t.kind == object {
				if c != '"' {
					return t, errJSON
				}
				if m.name, err = r.string(); err != nil {
					return t, err
				}
				if t.get(m.name) != nil {
					return t, errJSON
				}
				if r.space() != ':' {
					return t, errJSON
				}
				r.i++
			}
			if m.value, err = r.typed(depth + 1); err != nil {
				return t, err
			}
			t.members = append(t.members, m)
			c = r.space()
			r.i++
			if c == closing {
				return t, nil
			} else if c != ',' {
				return t, errJSON
			}
		}
	}
	t.text, t.kind, err = r.word()
	return t, err
}

func (r *reader) loose(depth int) (any, error) {
	if depth > maxDepth {
		return nil, errJSON
	}
	switch r.space() {
	case '"':
		return r.string()
	case '[':
		r.i++
		list := []any{}
		if r.space() == ']' {
			r.i++
			return list, nil
		}
		for {
			v, err := r.loose(depth + 1)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
			c := r.space()
			r.i++
			if c == ']' {
				return list, nil
			} else if c != ',' {
				return nil, errJSON
			}
		}
	case '{':
		r.i++
		o := Object{}
		if r.space() == '}' {
			r.i++
			return o, nil
		}
		for {
			if r.space() != '"' {
				return nil, errJSON
			}
			name, err := r.string()
			if err != nil {
				return nil, err
			}
			if _, seen := o[name]; seen || r.space() != ':' {
				return nil, errJSON
			}
			r.i++
			if o[name], err = r.loose(depth + 1); err != nil {
				return nil, err
			}
			c := r.space()
			r.i++
			if c == '}' {
				return o, nil
			} else if c != ',' {
				return nil, errJSON
			}
		}
	}
	w, k, err := r.word()
	switch {
	case err != nil || k == null:
		return nil, err
	case k == boolean:
		return w == "true", nil
	}
	return json.Number(w), nil
}

func parseTyped(b []byte) (typed, error) {
	if !utf8.Valid(b) {
		return typed{}, errJSON
	}
	r := reader{s: string(b)}
	t, err := r.typed(0)
	if err == nil && r.space() != 0 {
		err = errJSON
	}
	return t, err
}

func parseFast(b []byte) (Object, error) {
	if !utf8.Valid(b) {
		return nil, errJSON
	}
	r := reader{s: string(b)}
	v, err := r.loose(0)
	o, ok := v.(Object)
	if err == nil && (r.space() != 0 || !ok) {
		err = errJSON
	}
	return o, err
}

// write gives the same bytes as Marshal: names in alphabetical order, nothing else escaped than needed.
func (t *typed) write(b *bytes.Buffer) {
	switch t.kind {
	case str:
		quote(b, t.text)
	case array, object:
		open, closing := byte('['), byte(']')
		members := t.members
		if t.kind == object {
			open, closing = '{', '}'
			if !slices.IsSortedFunc(members, byName) {
				members = slices.Clone(members)
				slices.SortFunc(members, byName)
			}
		}
		b.WriteByte(open)
		for i := range members {
			if i > 0 {
				b.WriteByte(',')
			}
			if t.kind == object {
				quote(b, members[i].name)
				b.WriteByte(':')
			}
			members[i].value.write(b)
		}
		b.WriteByte(closing)
	default:
		b.WriteString(t.text)
	}
}

func byName(a, b member) int { return strings.Compare(a.name, b.name) }

func quote(b *bytes.Buffer, s string) {
	if strings.ContainsFunc(s, func(r rune) bool {
		return r < ' ' || r == '"' || r == '\\' || r == '\u2028' || r == '\u2029' || r == 0x7f
	}) {
		out, _ := Marshal(s)
		b.Write(out)
		return
	}
	b.WriteByte('"')
	b.WriteString(s)
	b.WriteByte('"')
}

// references reads every element, as finding the patients of a record does.
func (t *typed) references(found *int) {
	if t.kind == object {
		if r := t.get("reference"); r != nil && r.kind == str {
			*found++
		}
	}
	for i := range t.members {
		t.members[i].value.references(found)
	}
}

func references(v any, found *int) {
	switch v := v.(type) {
	case Object:
		if _, ok := v["reference"].(string); ok {
			*found++
		}
		for _, x := range v {
			references(x, found)
		}
	case []any:
		for _, x := range v {
			references(x, found)
		}
	}
}

// sampleRecords are made up, in the sizes that servers usually see.
func sampleRecords() map[string][]byte {
	observation := `{"resourceType":"Observation","status":"final","category":[{"coding":[{"system":"http://terminology.hl7.org/CodeSystem/observation-category","code":"laboratory","display":"Laboratory"}]}],"code":{"coding":[{"system":"http://loinc.org","code":"718-7","display":"Hemoglobin [Mass/volume] in Blood"}],"text":"Hemoglobin"},"subject":{"reference":"Patient/%d"},"effectiveDateTime":"2026-01-02T09:30:00+05:45","issued":"2026-01-02T10:00:00.000Z","performer":[{"reference":"Practitioner/p1"}],"valueQuantity":{"value":13.50,"unit":"g/dL","system":"http://unitsofmeasure.org","code":"g/dL"},"referenceRange":[{"low":{"value":12.0,"unit":"g/dL"},"high":{"value":16.0,"unit":"g/dL"}}]}`
	patient := `{"resourceType":"Patient","identifier":[{"system":"https://example.org/ids","value":"A-1001"}],"active":true,"name":[{"use":"official","family":"Example","given":["Asha","Devi"]},{"text":"आशा उदाहरण"}],"telecom":[{"system":"phone","value":"+977 1 555 0100"}],"gender":"female","birthDate":"1984-05-06","address":[{"line":["1 Example Road"],"city":"Exampletown","country":"NP"}]}`
	var b strings.Builder
	b.WriteString(`{"resourceType":"Bundle","type":"collection","entry":[`)
	for i := range 100 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"fullUrl":"urn:uuid:` + strconv.Itoa(i) + `","resource":` + fmt.Sprintf(observation, i) + `}`)
	}
	b.WriteString(`]}`)
	return map[string][]byte{"patient": []byte(patient), "observation": fmt.Appendf(nil, observation, 1), "bundle100": []byte(b.String())}
}

func TestTypedRecordGivesTheSameResult(t *testing.T) {
	samples := sampleRecords()
	samples["odd"] = []byte(` {"b":[],"a":{},"é":"\u00e9\"\\\n<&>","n":[1.50,-0,1e3,null,true]} `)
	for name, b := range samples {
		o, err := Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		want, err := Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		x, err := parseTyped(b)
		if err != nil {
			t.Fatal(name, err)
		}
		var got bytes.Buffer
		x.write(&got)
		if !bytes.Equal(got.Bytes(), want) {
			t.Errorf("%s: typed\n%s\nwant\n%s", name, got.Bytes(), want)
		}
		f, err := parseFast(b)
		if err != nil {
			t.Fatal(name, err)
		}
		if out, _ := Marshal(f); !bytes.Equal(out, want) {
			t.Errorf("%s: fastmap\n%s", name, out)
		}
	}
}

func BenchmarkRecord(b *testing.B) {
	for _, name := range []string{"patient", "observation", "bundle100"} {
		body := sampleRecords()[name]
		o, _ := Parse(body)
		x, _ := parseTyped(body)
		run := func(what string, f func()) {
			b.Run(name+"/"+what, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					f()
				}
			})
		}
		run("read/map", func() { Parse(body) })
		run("read/fastmap", func() { parseFast(body) })
		run("read/typed", func() { parseTyped(body) })
		run("walk/map", func() { n := 0; references(o, &n) })
		run("walk/typed", func() { n := 0; x.references(&n) })
		run("write/map", func() { Marshal(o) })
		run("write/typed", func() { var out bytes.Buffer; x.write(&out) })
	}
}

// TestRecordMemory shows how much memory a record keeps while the server works on it.
func TestRecordMemory(t *testing.T) {
	const n = 300
	for _, name := range []string{"patient", "observation", "bundle100"} {
		body := sampleRecords()[name]
		size := func(read func() any) uint64 {
			keep := make([]any, n)
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			for i := range keep {
				keep[i] = read()
			}
			runtime.GC()
			runtime.ReadMemStats(&after)
			runtime.KeepAlive(keep)
			return (after.HeapAlloc - before.HeapAlloc) / n
		}
		t.Logf("%-12s json %7d   map %7d   fastmap %7d   typed %7d bytes", name, len(body),
			size(func() any { o, _ := Parse(body); return o }),
			size(func() any { o, _ := parseFast(body); return o }),
			size(func() any { x, _ := parseTyped(body); return x }))
	}
}
