// Package fhir reads and checks FHIR R4 JSON.
package fhir

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxDepth         = 50
	maxNumberLength  = 64
	maxExponentValue = 100
)

// Object is a JSON object. Numbers are kept as [json.Number], never float64,
// because FHIR requires 1.50 to stay 1.50.
type Object = map[string]any

// Parse reads one JSON object. It is stricter than encoding/json where being lenient
// could change the meaning of a record: repeated names and bad text are errors.
// Error messages never repeat the content, which may be about a patient.
func Parse(b []byte) (Object, error) {
	v, err := parse(b)
	if err != nil {
		return nil, err
	}
	o, ok := v.(Object)
	if !ok {
		return nil, errors.New("the body must be a JSON object")
	}
	return o, nil
}

func parse(b []byte) (any, error) {
	if !utf8.Valid(b) {
		return nil, errors.New("the body is not valid UTF-8 text")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	v, err := parseValue(d, 0)
	if err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, fmt.Errorf("the body is not valid JSON near byte %d", d.InputOffset())
		}
		return nil, err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("there is extra content after the resource")
	}
	return v, nil
}

// PostgreSQL can't store this character.
var errNUL = errors.New("text can't contain the character U+0000")

func parseValue(d *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("the JSON is nested too deeply")
	}
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t := token.(type) {
	case json.Delim:
		if t == '[' {
			list := []any{}
			for d.More() {
				v, err := parseValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				list = append(list, v)
			}
			_, err := d.Token() // the closing bracket
			return list, err
		}
		object := Object{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			name := key.(string) // the decoder only allows text here
			if strings.ContainsRune(name, 0) {
				return nil, errNUL
			}
			if _, seen := object[name]; seen {
				return nil, errors.New("a JSON object has the same name twice")
			}
			if object[name], err = parseValue(d, depth+1); err != nil {
				return nil, err
			}
		}
		_, err := d.Token()
		return object, err
	case json.Number:
		return t, checkNumber(string(t))
	case string:
		if strings.ContainsRune(t, 0) {
			return nil, errNUL
		}
	}
	return token, nil
}

// checkNumber limits size because PostgreSQL writes 1e100000 out in full,
// which would let a tiny request use a lot of memory.
func checkNumber(s string) error {
	_, exponent, found := strings.Cut(strings.ToLower(s), "e")
	n, err := strconv.Atoi(exponent)
	if len(s) > maxNumberLength || found && (err != nil || n > maxExponentValue || n < -maxExponentValue) {
		return errors.New("a number is too large or too precise")
	}
	return nil
}

// Marshal writes compact JSON with names in alphabetical order.
func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
