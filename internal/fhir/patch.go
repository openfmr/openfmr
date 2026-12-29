package fhir

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

// Patch is a list of changes to a resource, as JSON Patch (RFC 6902) describes them.
type Patch []patchStep

type patchStep struct {
	op         string
	path, from []string
	value      any
}

const (
	maxPatchSteps = 1000
	// maxPatchSize is how many values a patched resource may have. Each "copy" can double it.
	maxPatchSize = 500000
)

// ErrPatchTest means that a "test" step found something else than the caller expected.
var ErrPatchTest = errors.New("a test in the patch failed, so nothing was changed")

// ReadPatch reads a JSON Patch. Like those of [Parse], its errors never repeat the content.
func ReadPatch(b []byte) (Patch, error) {
	v, err := parse(b)
	if err != nil {
		return nil, err
	}
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return nil, errors.New("a JSON Patch is a list of changes")
	}
	if len(list) > maxPatchSteps {
		return nil, fmt.Errorf("a patch may have at most %d changes", maxPatchSteps)
	}
	var p Patch
	for i, item := range list {
		wrong := func(text string) (Patch, error) { return nil, fmt.Errorf("change %d of the patch %s", i+1, text) }
		o, _ := item.(Object)
		s := patchStep{}
		s.op, _ = o["op"].(string)
		var needValue, needFrom bool
		switch s.op {
		case "add", "replace", "test":
			needValue = true
		case "move", "copy":
			needFrom = true
		case "remove":
		default:
			return wrong("must have an op: add, remove, replace, move, copy or test")
		}
		if s.path, ok = pointer(o["path"]); !ok {
			return wrong(`must have a path, such as "/name/0/family"`)
		}
		if s.from, ok = pointer(o["from"]); needFrom && !ok {
			return wrong(`must have a from, such as "/name/0"`)
		}
		if s.value, ok = o["value"]; needValue && !ok {
			return wrong("must have a value")
		}
		if s.op == "move" && len(s.path) > len(s.from) && strings.Join(s.path[:len(s.from)], "\x00") == strings.Join(s.from, "\x00") {
			return wrong("moves something into itself")
		}
		p = append(p, s)
	}
	return p, nil
}

// pointer reads an address inside a JSON value (RFC 6901).
func pointer(v any) ([]string, bool) {
	s, ok := v.(string)
	if !ok || s != "" && s[0] != '/' {
		return nil, false
	}
	if s == "" {
		return nil, true
	}
	parts := strings.Split(s[1:], "/")
	for i := range parts {
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(parts[i], "~1", "/"), "~0", "~")
	}
	return parts, true
}

// Apply returns the changed resource. It may reuse parts of o, so o must not be used afterwards.
func (p Patch) Apply(o Object) (Object, error) {
	var doc any = o
	size := count(doc)
	for i, s := range p {
		wrong := func(text string) (Object, error) { return nil, fmt.Errorf("change %d of the patch %s", i+1, text) }
		value := s.value
		var err error
		switch s.op {
		case "move", "copy":
			found, ok := at(doc, s.from)
			if !ok {
				return wrong("has a from that is not in the record")
			}
			value = found
			if s.op == "move" {
				doc, err = change(doc, s.from, "remove", nil)
			}
		case "test":
			if found, ok := at(doc, s.path); !ok || !sameJSON(found, value) {
				return nil, ErrPatchTest
			}
			continue
		}
		if err == nil {
			op := s.op
			if op == "move" || op == "copy" {
				op = "add"
			}
			if op == "add" && s.op != "move" {
				if size += count(value); size > maxPatchSize {
					return wrong("makes the record too large")
				}
			}
			doc, err = change(doc, s.path, op, clone(value))
		}
		if err != nil {
			return wrong(err.Error())
		}
	}
	changed, ok := doc.(Object)
	if !ok {
		return nil, errors.New("the patch does not leave a resource")
	}
	return changed, nil
}

var errNoPlace = errors.New("has a path that is not in the record")

// change returns v with one change made at path.
func change(v any, path []string, op string, value any) (any, error) {
	if len(path) == 0 {
		if op == "remove" {
			return nil, errors.New("can't remove the whole record")
		}
		return value, nil
	}
	name, last := path[0], len(path) == 1
	switch v := v.(type) {
	case Object:
		inner, exists := v[name]
		if !exists && !(last && op == "add") {
			return nil, errNoPlace
		}
		if last && op == "remove" {
			delete(v, name)
			return v, nil
		}
		changed, err := change(inner, path[1:], op, value)
		if err == nil {
			v[name] = changed
		}
		return v, err
	case []any:
		if last && op == "add" {
			i := len(v)
			if name != "-" {
				var ok bool
				if i, ok = index(name, len(v)+1); !ok {
					return nil, errNoPlace
				}
			}
			return append(v[:i:i], append([]any{value}, v[i:]...)...), nil
		}
		i, ok := index(name, len(v))
		if !ok {
			return nil, errNoPlace
		}
		if last && op == "remove" {
			return append(v[:i:i], v[i+1:]...), nil
		}
		changed, err := change(v[i], path[1:], op, value)
		if err == nil {
			v[i] = changed
		}
		return v, err
	}
	return nil, errNoPlace
}

func at(v any, path []string) (any, bool) {
	for _, name := range path {
		switch x := v.(type) {
		case Object:
			inner, ok := x[name]
			if !ok {
				return nil, false
			}
			v = inner
		case []any:
			i, ok := index(name, len(x))
			if !ok {
				return nil, false
			}
			v = x[i]
		default:
			return nil, false
		}
	}
	return v, true
}

func index(s string, length int) (int, bool) {
	i, err := strconv.Atoi(s)
	return i, err == nil && i >= 0 && i < length && strconv.Itoa(i) == s
}

func clone(v any) any {
	switch v := v.(type) {
	case Object:
		c := make(Object, len(v))
		for name, inner := range v {
			c[name] = clone(inner)
		}
		return c
	case []any:
		c := make([]any, len(v))
		for i, inner := range v {
			c[i] = clone(inner)
		}
		return c
	}
	return v
}

func count(v any) int {
	n := 1
	switch v := v.(type) {
	case Object:
		for _, inner := range v {
			n += count(inner)
		}
	case []any:
		for _, inner := range v {
			n += count(inner)
		}
	}
	return n
}

// sameJSON compares as RFC 6902 wants it: numbers by their value, so that 1.0 is 1.
func sameJSON(a, b any) bool {
	switch a := a.(type) {
	case Object:
		b, ok := b.(Object)
		if !ok || len(a) != len(b) {
			return false
		}
		for name, inner := range a {
			other, ok := b[name]
			if !ok || !sameJSON(inner, other) {
				return false
			}
		}
		return true
	case []any:
		b, ok := b.([]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for i := range a {
			if !sameJSON(a[i], b[i]) {
				return false
			}
		}
		return true
	case json.Number:
		b, ok := b.(json.Number)
		if !ok {
			return false
		}
		x, okX := new(big.Rat).SetString(string(a)) // their size is limited by checkNumber
		y, okY := new(big.Rat).SetString(string(b))
		return okX && okY && x.Cmp(y) == 0
	}
	return a == b
}
