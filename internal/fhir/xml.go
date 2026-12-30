package fhir

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// FHIR can be written as JSON or XML. The engine only works with the JSON form: XML is turned into it
// when it comes in, and back when it goes out. See https://hl7.org/fhir/R4/xml.html

const (
	fhirSpace   = "http://hl7.org/fhir"
	xhtmlSpace  = "http://www.w3.org/1999/xhtml"
	schemaSpace = "http://www.w3.org/2001/XMLSchema-instance" // says where a schema is
)

// ErrNotXML is for a resource with something that only JSON can hold.
var ErrNotXML = errors.New("this can't be written as XML")

// ParseXML reads a resource written as XML into the same form as [Parse]. The issues are what that form
// can't show, such as an unknown attribute; [Validate] finds the rest. Error messages never repeat the
// content, which may be about a patient.
func ParseXML(b []byte) (Object, []Issue, error) {
	r := &xmlReader{}
	o, err := r.read(b, "")
	if err != nil {
		return nil, nil, err
	}
	return o, r.issues, nil
}

// xmlReader reads one resource.
type xmlReader struct {
	d      *xml.Decoder
	body   []byte
	issues []Issue
	seen   func(path string, offset int) // called for each element, if set
}

var (
	errCharset    = errors.New("the XML must be in UTF-8")
	errDoctype    = errors.New("the XML must not have a DOCTYPE")
	errDeepXML    = errors.New("the XML is nested too deeply")
	errMoreXML    = errors.New("there is extra content after the resource")
	errNoResource = errors.New(`the XML must be a FHIR resource, such as <Patient xmlns="http://hl7.org/fhir">`)
)

// read reads the whole body. from is what to call the resource in paths, or "" for its type.
func (r *xmlReader) read(b []byte, from string) (Object, error) {
	if !utf8.Valid(b) {
		return nil, errCharset
	}
	r.body = bytes.TrimPrefix(b, []byte("\uFEFF"))
	r.d = xml.NewDecoder(bytes.NewReader(r.body))
	r.d.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		if strings.EqualFold(charset, "us-ascii") {
			return input, nil
		}
		return nil, errCharset
	}
	var o Object
	for {
		offset := int(r.d.InputOffset())
		token, err := r.token()
		if errors.Is(err, io.EOF) && o != nil {
			return o, nil
		} else if errors.Is(err, io.EOF) {
			return nil, errNoResource
		} else if err != nil {
			return nil, err
		}
		switch t := token.(type) {
		case xml.StartElement:
			if o != nil {
				return nil, errMoreXML
			}
			if t.Name.Space != fhirSpace {
				return nil, errNoResource
			}
			if from == "" {
				from = t.Name.Local
			}
			r.at(from, offset)
			if o, err = r.resource(t, from, 0); err != nil {
				return nil, err
			}
		case xml.CharData:
			if !blank(t) {
				return nil, errMoreXML
			}
		}
	}
}

// token returns the next one, other than comments and processing instructions.
func (r *xmlReader) token() (xml.Token, error) {
	for {
		t, err := r.d.Token()
		var syntax *xml.SyntaxError
		switch {
		case errors.Is(err, errCharset):
			return nil, errCharset
		case errors.As(err, &syntax):
			return nil, fmt.Errorf("the body is not valid XML near line %d", syntax.Line)
		case errors.Is(err, io.EOF):
			return nil, io.EOF
		case err != nil:
			line, _ := r.d.InputPos()
			return nil, fmt.Errorf("the body is not valid XML near line %d", line)
		}
		switch t.(type) {
		case xml.Directive:
			return nil, errDoctype
		case xml.Comment, xml.ProcInst:
			continue
		}
		return t, nil
	}
}

func (r *xmlReader) skip() error {
	for depth := 1; depth > 0; {
		t, err := r.token()
		if err != nil {
			return err
		}
		switch t.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		}
	}
	return nil
}

func (r *xmlReader) add(code Code, path, message string) {
	if len(r.issues) <= MaxIssues {
		r.issues = append(r.issues, Issue{Code: code, Path: printable(path), Message: message})
	}
}

func (r *xmlReader) at(path string, offset int) {
	if r.seen != nil {
		r.seen(path, offset)
	}
}

func blank(b []byte) bool { return len(bytes.TrimSpace(b)) == 0 }

// resource reads from after the start of a resource to its end.
func (r *xmlReader) resource(start xml.StartElement, path string, depth int) (Object, error) {
	typ := start.Name.Local
	if start.Name.Space != fhirSpace || !IsResource(typ) {
		return Object{"resourceType": typ}, r.skip() // Validate says that there is no such type
	}
	o, err := r.element(start, path, typ, depth)
	if o != nil {
		o["resourceType"] = typ
	}
	return o, err
}

// isAttribute reports whether XML writes an element as an attribute.
func isAttribute(typ, name string) bool {
	return name == "id" && !isA(typ, "Resource") || name == "url" && typ == "Extension"
}

// element reads from after the start of an object to its end. depth is how deep it is in the JSON form,
// for which the limit is the same as in [Parse], so that whatever is saved can be read again.
func (r *xmlReader) element(start xml.StartElement, path, typ string, depth int) (Object, error) {
	if depth > maxDepth {
		return nil, errDeepXML
	}
	d, o := definitions[typ], Object{}
	r.attributes(start, path, func(name, value string) bool {
		if !isAttribute(typ, name) {
			return false
		}
		o[name] = value
		return true
	})

	lists, siblings, count := map[string][]any{}, map[string][]any{}, map[string]int{}
	last, text := 0, false
	for {
		offset := int(r.d.InputOffset())
		token, err := r.token()
		if err != nil {
			return nil, err
		}
		var t xml.StartElement
		switch token := token.(type) {
		case xml.StartElement:
			t = token
		case xml.CharData:
			if !text && !blank(token) {
				text = true
				r.add(StrayText, path, "must not have text between its elements")
			}
			continue
		case xml.EndElement:
			for name := range count {
				if list := lists[name]; slices.ContainsFunc(list, notNil) {
					o[name] = list
				}
				if list := siblings[name]; slices.ContainsFunc(list, notNil) {
					o["_"+name] = list
				}
			}
			return o, nil
		}

		name := t.Name.Local
		at, sibling := path+"."+name, path+"._"+name
		e := d.elements[name]
		problem := Code("")
		switch {
		case e == nil || t.Name.Space != fhirSpace && e.typ != "xhtml":
			problem = UnknownElement
			r.add(problem, at, "is not an element of "+typ)
		case isAttribute(typ, name):
			problem = UnknownElement
			r.add(problem, at, "must be an attribute")
		case !e.repeats && count[name] > 0:
			problem = TooMany
			r.add(problem, at, "must be there only once")
		}
		if problem != "" {
			r.at(at, offset)
			if err := r.skip(); err != nil {
				return nil, err
			}
			continue
		}
		if place := slices.Index(d.order, name); place < last {
			r.add(WrongOrder, at, "must come before "+d.order[last])
		} else {
			last = place
		}
		inner := depth + 1
		if e.repeats {
			at, sibling = fmt.Sprintf("%s[%d]", at, count[name]), fmt.Sprintf("%s[%d]", sibling, count[name])
			inner++
		}
		count[name]++
		r.at(at, offset)

		var value, more any
		switch {
		case e.typ == "xhtml":
			if err := r.skip(); err != nil {
				return nil, err
			}
			value = string(r.body[offset:r.d.InputOffset()])
		case primitives[e.typ] != nil:
			r.at(sibling, offset)
			value, more, err = r.primitive(t, at, sibling, e.typ, inner)
		case e.typ == "Resource":
			value, err = r.wrapped(t, at, inner)
		default:
			value, err = r.element(t, at, e.typ, inner)
		}
		if err != nil {
			return nil, err
		}
		if e.repeats {
			lists[name], siblings[name] = append(lists[name], value), append(siblings[name], more)
			continue
		}
		if value != nil {
			o[name] = value
		}
		if more != nil {
			o["_"+name] = more
		}
	}
}

func notNil(v any) bool { return v != nil }

// attributes calls take for each attribute that is part of FHIR, and reports those that it refuses.
func (r *xmlReader) attributes(start xml.StartElement, path string, take func(name, value string) bool) {
	seen := map[xml.Name]bool{}
	for _, a := range start.Attr {
		if a.Name.Space == "xmlns" || a.Name.Space == schemaSpace || a.Name.Space == "" && a.Name.Local == "xmlns" {
			continue
		}
		at := path + "." + a.Name.Local
		if seen[a.Name] {
			r.add(TooMany, at, "must be there only once")
		} else if a.Name.Space != "" || !take(a.Name.Local, a.Value) {
			r.add(UnknownElement, at, "is not an attribute of this element")
		}
		seen[a.Name] = true
	}
}

// primitive reads a simple value, and its id and extensions, which JSON keeps in another element.
func (r *xmlReader) primitive(start xml.StartElement, path, sibling, typ string, depth int) (value, more any, err error) {
	if depth > maxDepth {
		return nil, nil, errDeepXML
	}
	rest := start
	rest.Attr = nil
	for _, a := range start.Attr {
		if a.Name.Space == "" && a.Name.Local == "value" && value == nil {
			value = simple(typ, a.Value)
		} else {
			rest.Attr = append(rest.Attr, a)
		}
	}
	o, err := r.element(rest, sibling, "Element", depth)
	if err != nil {
		return nil, nil, err
	}
	if len(o) > 0 {
		more = o
	} else if value == nil {
		r.add(Empty, path, "must have a value")
	}
	return value, more, nil
}

// simple returns a value as JSON has it. What is not right stays text, and Validate reports it.
func simple(typ, s string) any {
	switch {
	case typ == "boolean" && s == "true":
		return true
	case typ == "boolean" && s == "false":
		return false
	case typ == "decimal" || isA(typ, "integer"):
		if s != "" && (s[0] == '-' || s[0] >= '0' && s[0] <= '9') && s[len(s)-1] > ' ' && json.Valid([]byte(s)) && checkNumber(s) == nil {
			return json.Number(s)
		}
	}
	return s
}

// wrapped reads an element that has a whole resource in it, such as contained.
func (r *xmlReader) wrapped(start xml.StartElement, path string, depth int) (any, error) {
	r.attributes(start, path, func(string, string) bool { return false })
	var found Object
	for {
		offset := int(r.d.InputOffset())
		token, err := r.token()
		if err != nil {
			return nil, err
		}
		switch t := token.(type) {
		case xml.CharData:
			if !blank(t) {
				r.add(StrayText, path, "must not have text between its elements")
			}
		case xml.StartElement:
			if found != nil {
				r.add(TooMany, path, "must have only one resource in it")
				if err := r.skip(); err != nil {
					return nil, err
				}
				continue
			}
			r.at(path+".resourceType", offset)
			if found, err = r.resource(t, path, depth); err != nil {
				return nil, err
			}
		case xml.EndElement:
			if found == nil {
				found = Object{} // Validate says that it is not a resource
			}
			return found, nil
		}
	}
}

// WriteXML writes a resource, given in the form of [Parse], as XML.
func WriteXML(o Object) ([]byte, error) {
	var w xmlWriter
	w.WriteString(xml.Header)
	if err := w.resource(o, ` xmlns="`+fhirSpace+`"`); err != nil {
		return nil, err
	}
	return w.Bytes(), nil
}

type xmlWriter struct{ bytes.Buffer }

func (w *xmlWriter) resource(o Object, space string) error {
	typ, _ := o["resourceType"].(string)
	if !IsResource(typ) {
		return ErrNotXML
	}
	return w.element(typ, typ, space, o)
}

func (w *xmlWriter) attribute(name, value string) {
	w.WriteString(" " + name + `="`)
	xml.EscapeText(w, []byte(value)) // also what would be changed when it is read again, such as line ends
	w.WriteByte('"')
}

// element writes an object. It fails rather than leave something out.
func (w *xmlWriter) element(tag, typ, attributes string, o Object) error {
	d := definitions[typ]
	if d == nil {
		return ErrNotXML
	}
	w.WriteString("<" + tag + attributes)
	left := len(o)
	if isA(typ, "Resource") {
		left-- // its type is the name of the tag
	}
	for _, name := range []string{"id", "url"} {
		if value, there := o[name]; there && isAttribute(typ, name) {
			s, ok := value.(string)
			if !ok {
				return ErrNotXML
			}
			w.attribute(name, s)
			left--
		}
	}
	if left == 0 {
		w.WriteString("/>")
		return nil
	}
	w.WriteByte('>')
	for _, name := range d.order {
		value, there := o[name]
		more, extended := o["_"+name]
		if !there && !extended || isAttribute(typ, name) {
			continue
		}
		if there {
			left--
		}
		if extended {
			left--
		}
		e := d.elements[name]
		if !e.repeats {
			if err := w.value(name, e.typ, value, more); err != nil {
				return err
			}
			continue
		}
		values, ok := value.([]any)
		mores, alsoOK := more.([]any)
		if there && !ok || extended && !alsoOK {
			return ErrNotXML
		}
		for i := range max(len(values), len(mores)) {
			var value, more any
			if i < len(values) {
				value = values[i]
			}
			if i < len(mores) {
				more = mores[i]
			}
			if err := w.value(name, e.typ, value, more); err != nil {
				return err
			}
		}
	}
	if left != 0 {
		return ErrNotXML
	}
	w.WriteString("</" + tag + ">")
	return nil
}

func (w *xmlWriter) value(name, typ string, value, more any) error {
	if primitives[typ] == nil {
		o, ok := value.(Object)
		if !ok || more != nil {
			return ErrNotXML
		}
		if typ != "Resource" {
			return w.element(name, typ, "", o)
		}
		w.WriteString("<" + name + ">")
		if err := w.resource(o, ""); err != nil {
			return err
		}
		w.WriteString("</" + name + ">")
		return nil
	}
	if typ == "xhtml" {
		s, ok := value.(string)
		if !ok || more != nil {
			return ErrNotXML
		}
		return w.xhtml(s)
	}
	var b xmlWriter
	switch value := value.(type) {
	case nil:
	case string:
		b.attribute("value", value)
	case bool, json.Number:
		b.attribute("value", fmt.Sprint(value))
	default:
		return ErrNotXML
	}
	if more == nil {
		w.WriteString("<" + name + b.String() + "/>")
		return nil
	}
	o, ok := more.(Object)
	if !ok {
		return ErrNotXML
	}
	return w.element(name, "Element", b.String(), o)
}

// xhtml writes narrative text, which can have names for characters that only HTML knows, such as &nbsp;.
func (w *xmlWriter) xhtml(s string) error {
	d := xml.NewDecoder(strings.NewReader(s))
	d.Entity = xml.HTMLEntity
	depth, open := 0, false // open is whether the last tag still needs its >
	shut := func() {
		if open {
			w.WriteByte('>')
			open = false
		}
	}
	for {
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return ErrNotXML
		}
		switch t := token.(type) {
		case xml.StartElement:
			shut()
			w.WriteString("<" + t.Name.Local)
			if depth == 0 {
				w.WriteString(` xmlns="` + xhtmlSpace + `"`)
			}
			seen := map[string]bool{}
			for _, a := range t.Attr {
				name := a.Name.Local
				if a.Name.Space != "" {
					name = "xml:" + name // the only other kind that is allowed
				}
				if name != "xmlns" && !seen[name] {
					w.attribute(name, a.Value)
				}
				seen[name] = true
			}
			depth, open = depth+1, true
		case xml.EndElement:
			depth--
			if open && slices.Contains([]string{"br", "hr", "img", "col"}, t.Name.Local) {
				w.WriteString("/>") // a browser would take <br></br> for two
				open = false
				continue
			}
			shut()
			w.WriteString("</" + t.Name.Local + ">")
		case xml.CharData:
			if depth > 0 {
				shut()
				xhtmlText.WriteString(w, string(t))
			}
		}
	}
}

var xhtmlText = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\r", "&#xD;")
