package fhir

import (
	"encoding/xml"
	"errors"
	"io"
	"slices"
	"strings"
)

// FHIR only allows formatting in narrative text. Anything active, such as a script,
// could run in the browser of whoever views the record.
var (
	xhtmlTags = strings.Fields(`a abbr acronym b big blockquote br caption cite code col colgroup dd dfn div dl dt
		em h1 h2 h3 h4 h5 h6 hr i img li ol p pre q samp small span strong sub sup table tbody td tfoot th thead tr tt ul var`)
	xhtmlAttributes = strings.Fields(`abbr align alt axis border cellhalign cellpadding cellspacing cellvalign char charoff
		cite class colspan dir frame headers height href hspace id lang longdesc name nowrap rel rev rowspan rules scope
		span src start summary title type valign value vspace width xmlns`)
	xhtmlLinks = []string{"http:", "https:", "mailto:", "tel:", "#", "data:image/png;", "data:image/jpeg;", "data:image/gif;"}
)

func xhtml(v any) string {
	const message = "must be a <div> with only basic formatting"
	s, ok := v.(string)
	if !ok {
		return message
	}
	d := xml.NewDecoder(strings.NewReader(s))
	d.Entity = xml.HTMLEntity
	depth, roots := 0, 0
	for {
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			if roots != 1 {
				return message
			}
			return ""
		}
		if err != nil {
			return message
		}
		switch t := token.(type) {
		case xml.StartElement:
			if depth == 0 {
				roots++
				if t.Name.Local != "div" {
					return message
				}
			}
			depth++
			if t.Name.Space != "http://www.w3.org/1999/xhtml" || !slices.Contains(xhtmlTags, t.Name.Local) {
				return message
			}
			for _, a := range t.Attr {
				if !allowedAttribute(a) {
					return message
				}
			}
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(string(t)) != "" {
				return message
			}
		case xml.Comment:
		default: // processing instructions and document types
			return message
		}
	}
}

func allowedAttribute(a xml.Attr) bool {
	if a.Name.Space != "" && a.Name.Space != "xml" && a.Name.Space != "http://www.w3.org/XML/1998/namespace" {
		return false
	}
	if !slices.Contains(xhtmlAttributes, a.Name.Local) {
		return false
	}
	switch a.Name.Local {
	case "href", "src", "cite", "longdesc":
		value := strings.ToLower(a.Value)
		return slices.ContainsFunc(xhtmlLinks, func(p string) bool { return strings.HasPrefix(value, p) })
	}
	return true
}
