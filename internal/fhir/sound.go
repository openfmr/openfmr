package fhir

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Sound returns a copy of a resource without the parts that [Validate] says are not written as FHIR
// wants, so that its profiles can be checked at the same time. ok is false if that is not possible.
// What the profiles then say about these parts means nothing; [Unrelated] removes it.
func Sound(o Object, issues []Issue) (sound Object, ok bool) {
	typ, _ := o["resourceType"].(string)
	if len(issues) >= MaxIssues || !IsResource(typ) {
		return nil, false // there may be more that is not known
	}
	broken := slices.DeleteFunc(slices.Clone(issues), func(i Issue) bool { return !i.malformed() })
	if len(broken) == 0 {
		return o, true
	}
	sound = clone(o).(Object)
	for _, i := range broken {
		path, isType := strings.CutSuffix(i.Path, ".resourceType")
		steps := splitSteps(path)
		if len(steps) < 2 || isType && len(steps) < 3 || !remove(sound, steps[1:]) {
			return nil, false
		}
	}
	// Anything else that is still not right was not found the first time.
	return sound, !slices.ContainsFunc(Validate(typ, sound), func(left Issue) bool {
		return left.malformed() && !slices.ContainsFunc(broken, func(i Issue) bool { return overlap(left.Path, i.Path) })
	})
}

// malformed reports whether the problem is in how something is written, so that other checks could
// misunderstand it.
func (i Issue) malformed() bool {
	switch i.Code {
	case UnknownElement, WrongType, WrongValue, Empty, TooComplex:
		return !i.Local
	}
	return false
}

// Unrelated returns what profiles say about other parts of a resource than issues do.
func Unrelated(found []Finding, issues []Issue) []Finding {
	return slices.DeleteFunc(slices.Clone(found), func(f Finding) bool {
		return slices.ContainsFunc(issues, func(i Issue) bool {
			if i.malformed() {
				return overlap(f.Path, i.Path)
			}
			return i.Path == f.Path && i.Code != Rule && f.Code != Rule && !i.Local
		})
	})
}

// overlap reports whether one path is the other, or something inside it.
func overlap(a, b string) bool {
	if len(a) < len(b) {
		a, b = b, a
	}
	rest, ok := strings.CutPrefix(a, b)
	return ok && (rest == "" || rest[0] == '.' || rest[0] == '[')
}

// splitSteps splits Patient.name[0].family into Patient, name, [0] and family.
func splitSteps(path string) (steps []string) {
	for _, part := range strings.Split(path, ".") {
		name, rest, more := strings.Cut(part, "[")
		steps = append(steps, name)
		for more {
			var index string
			index, rest, _ = strings.Cut(rest, "]")
			steps = append(steps, "["+index+"]")
			_, rest, more = strings.Cut(rest, "[")
		}
	}
	return steps
}

// remove takes one part out of a resource. The places of others in a list stay the same.
func remove(at any, steps []string) bool {
	step, last := steps[0], len(steps) == 1
	if index, ok := strings.CutPrefix(step, "["); ok {
		list, _ := at.([]any)
		i, err := strconv.Atoi(strings.TrimSuffix(index, "]"))
		if err != nil || i >= len(list) {
			return false
		}
		if last {
			list[i] = nil
			return true
		}
		return remove(list[i], steps[1:])
	}
	o, _ := at.(Object)
	value, there := o[step]
	if !there {
		return o != nil // XML that could not be read is left out already
	}
	if last {
		delete(o, step)
		return true
	}
	return remove(value, steps[1:])
}

// Position is where something is in a text. Both start at 1.
type Position struct{ Line, Column int }

// Positions finds where the parts of a resource are in the JSON or XML that it was read from. For a part that
// is not there, such as a missing element, it gives the closest one around it. from is the path of the
// resource in the text, such as Parameters.parameter[0].resource, or its type.
func Positions(body []byte, isXML bool, from string, paths []string) map[string]Position {
	wanted := map[string]bool{}
	around := func(path string) []string { // the path and everything around it
		steps := splitSteps(path)
		steps[0] = from
		list, at := []string{from}, from
		for _, step := range steps[1:] {
			if step[:min(1, len(step))] != "[" {
				at += "."
			}
			at += step
			list = append(list, at)
		}
		return list
	}
	for _, path := range paths {
		for _, p := range around(path) {
			wanted[p] = true
		}
	}

	offsets := map[string]int{}
	seen := func(path string, offset int) {
		if _, found := offsets[path]; wanted[path] && !found {
			offsets[path] = offset
		}
	}
	root, _, _ := strings.Cut(from, ".")
	if isXML {
		body = bytes.TrimPrefix(body, []byte("\uFEFF"))
		if _, err := (&xmlReader{seen: seen}).read(body, root); err != nil {
			return nil
		}
	} else if walkJSON(body, root, seen) != nil {
		return nil
	}

	// From the start to the end only once, however many there are.
	order := slices.Sorted(maps.Values(offsets))
	positions := map[int]Position{}
	at, line, begin := 0, 1, 0
	for _, offset := range order {
		for ; at < offset; at++ {
			if body[at] == '\n' {
				line, begin = line+1, at+1
			}
		}
		if _, known := positions[offset]; !known {
			positions[offset] = Position{line, utf8.RuneCount(body[begin:offset]) + 1}
		}
	}
	found := map[string]Position{}
	for _, path := range paths {
		for _, p := range slices.Backward(around(path)) {
			if offset, ok := offsets[p]; ok {
				found[path] = positions[offset]
				break
			}
		}
	}
	return found
}

// walkJSON calls seen for each value.
func walkJSON(body []byte, root string, seen func(path string, offset int)) error {
	d := json.NewDecoder(bytes.NewReader(body))
	var walk func(path string) error
	walk = func(path string) error {
		// What comes before the next value: spaces, and the signs between values.
		start := int(d.InputOffset())
		for start < len(body) && strings.IndexByte(" \t\r\n:,", body[start]) >= 0 {
			start++
		}
		seen(path, start)
		t, err := d.Token()
		if err != nil {
			return err
		}
		switch t {
		case json.Delim('{'):
			for d.More() {
				name, err := d.Token()
				if err != nil {
					return err
				}
				if err := walk(path + "." + name.(string)); err != nil {
					return err
				}
			}
			_, err = d.Token()
		case json.Delim('['):
			for i := 0; d.More(); i++ {
				if err := walk(fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
			_, err = d.Token()
		}
		return err
	}
	return walk(root)
}
