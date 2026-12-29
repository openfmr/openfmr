package fhir

import (
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// FHIR only allows formatting in narrative text. Anything active, such as a script,
// could run in the browser of whoever views the record.
var (
	xhtmlTags = strings.Fields(`a abbr acronym b big blockquote br caption cite code col colgroup dd dfn div dl dt
		em h1 h2 h3 h4 h5 h6 hr i img li ol p pre q samp small span strong sub sup table tbody td tfoot th thead tr tt ul var`)
	xhtmlAttributes = strings.Fields(`abbr align alt axis border cellhalign cellpadding cellspacing cellvalign char charoff
		cite class colspan dir frame headers height href hspace id lang longdesc name nowrap rel rev rowspan rules scope
		span src start style summary title type valign value vspace width xmlns`)
	xhtmlSchemes = []string{"http", "https", "mailto", "tel", "ftp"}
	// These could load something from elsewhere, or cover the page that shows the record.
	// Escapes and comments could hide them.
	unsafeStyles = []string{"url", "image(", "image-set", "import", "expression", "behavior", "binding", "position", "\\", "/*", "@"}
)

// builtInImage is a picture that is part of the text itself, so nothing is loaded.
var builtInImage = regexp.MustCompile(`url\(['"]?data: ?image/(png|jpeg|gif);base64,[a-z0-9+/=]*['"]?\)`)

var imageData = regexp.MustCompile(`^data: ?image/(png|jpeg|gif);`)

// unsafeStyle is what xhtml returns for text that FHIR allows, but that this server does not save.
const unsafeStyle = "has a style that loads something or could cover the page, which this server does not save"

func xhtml(v any) string {
	const message = "must be a <div> with only basic formatting"
	s, ok := v.(string)
	if !ok {
		return message
	}
	d := xml.NewDecoder(strings.NewReader(s))
	d.Entity = xml.HTMLEntity
	depth, roots := 0, 0
	result := ""
	for {
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			if roots != 1 {
				return message
			}
			return result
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
				if a.Name.Local == "style" && !safeStyle(a.Value) {
					result = unsafeStyle // but something worse may follow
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
	value := strings.ToLower(a.Value)
	switch a.Name.Local {
	case "href", "src", "cite", "longdesc":
		return allowedLink(value) || a.Name.Local == "src" &&
			imageData.MatchString(value)
	}
	return true
}

func safeStyle(value string) bool {
	value = builtInImage.ReplaceAllString(strings.ToLower(value), "")
	return !slices.ContainsFunc(unsafeStyles, func(p string) bool { return strings.Contains(value, p) })
}

// allowedLink accepts links within the page or site, and links to a few safe kinds of address.
func allowedLink(s string) bool {
	// Browsers skip some of these characters, so "java\nscript:" would run.
	if strings.TrimSpace(s) != s || strings.ContainsFunc(s, unicode.IsControl) {
		return false
	}
	scheme, _, found := strings.Cut(s, ":")
	return !found || strings.ContainsAny(scheme, "/?#") || slices.Contains(xhtmlSchemes, scheme)
}
