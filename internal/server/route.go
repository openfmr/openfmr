package server

import (
	"bytes"
	"encoding/json"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/openfmr/openfmr/internal/auth"
	"github.com/openfmr/openfmr/internal/fhir"
)

// route works out what the caller wants from the method and address.
func route(r *request) (action, error) {
	parts := strings.Split(r.PathValue("rest"), "/")
	a := action{name: "unsupported"}
	if done, err := routeBulk(r.Method, parts, &a); done {
		return a, err
	}
	if !fhir.IsType(parts[0]) {
		return a, &problem{http.StatusNotFound, "not-supported", "the server does not support this address yet", nil}
	}
	a.typ = parts[0]
	if len(parts) == 2 && parts[1] == "_search" && r.Method == "POST" {
		a.name, a.permission, a.run = "search", auth.Search, (*Server).search
		return a, nil
	}
	if len(parts) == 2 && parts[1] == "$validate" {
		// Nothing is saved, but the answer says what may be saved, so it needs the same permission.
		a.name, a.permission, a.run = "validate", auth.Create, (*Server).validate
		if r.Method != "POST" {
			return a, &problem{http.StatusMethodNotAllowed, "not-supported", "send $validate as a POST", nil}
		}
		return a, nil
	}
	if last := len(parts) - 1; a.typ == "Patient" && (last == 1 || last == 2) && parts[last] == emergencyName {
		a.name, a.permission, a.run = "emergency-access", auth.Read, (*Server).emergencyAccess
		if last == 2 {
			if !fhir.ValidID(parts[1]) {
				return a, &problem{http.StatusNotFound, "not-found", "that is not a valid id", nil}
			}
			a.id = parts[1]
		}
		if r.Method != "POST" {
			return a, &problem{http.StatusMethodNotAllowed, "not-supported", "send " + emergencyName + " as a POST", nil}
		}
		return a, nil
	}
	if len(parts) == 2 && parts[1] == "_history" {
		// SMART counts this as a search, because the caller needs to know no ids.
		a.name, a.permission, a.run = "history-type", auth.Search, (*Server).history
		if r.Method != "GET" && r.Method != "HEAD" {
			return a, &problem{http.StatusMethodNotAllowed, "not-supported", "this address does not support " + r.Method, nil}
		}
		return a, nil
	}
	if len(parts) > 1 {
		if !fhir.ValidID(parts[1]) {
			return a, &problem{http.StatusNotFound, "not-found", "that is not a valid id", nil}
		}
		a.id = parts[1]
	}
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}

	switch {
	case len(parts) == 1:
		switch method {
		case "POST":
			a.name, a.permission, a.run = "create", auth.Create, (*Server).create
			return a, nil
		case "GET":
			a.name, a.permission, a.run = "search", auth.Search, (*Server).search
			return a, nil
		}
		if r.URL.RawQuery != "" { // the record is given by a search
			switch method {
			case "PUT":
				a.name, a.permission, a.run, a.conditional = "update", auth.Update, (*Server).update, true
				return a, nil
			case "DELETE":
				a.name, a.permission, a.run, a.conditional = "delete", auth.Delete, (*Server).delete, true
				return a, nil
			case "PATCH":
				a.name, a.permission, a.run, a.conditional = "patch", auth.Update, (*Server).update, true
				return a, nil
			}
		}
	case len(parts) == 2:
		switch method {
		case "GET":
			a.name, a.permission, a.run = "read", auth.Read, (*Server).read
			return a, nil
		case "PUT":
			a.name, a.permission, a.run = "update", auth.Update, (*Server).update
			return a, nil
		case "DELETE":
			a.name, a.permission, a.run = "delete", auth.Delete, (*Server).delete
			return a, nil
		case "PATCH":
			a.name, a.permission, a.run = "patch", auth.Update, (*Server).update
			return a, nil
		}
	case len(parts) == 3 && parts[2] == "$everything" && a.typ == "Patient":
		if method == "GET" {
			a.name, a.permission, a.run = "everything", auth.Read, (*Server).everything
			return a, nil
		}
	case len(parts) == 3 && parts[2] == "_history":
		if method == "GET" {
			a.name, a.permission, a.run = "history", auth.Read, (*Server).history
			return a, nil
		}
	case len(parts) == 4 && parts[2] == "_history":
		if method == "GET" {
			a.name, a.permission, a.run, a.version = "vread", auth.Read, (*Server).readVersion, parts[3]
			return a, nil
		}
	default:
		return a, &problem{http.StatusNotFound, "not-supported", "the server does not support this address yet", nil}
	}
	return a, &problem{http.StatusMethodNotAllowed, "not-supported", "this address does not support " + r.Method, nil}
}

// checkFormat refuses requests for formats and features the server would otherwise silently ignore.
func checkFormat(r *request) error {
	if r.action.name == "export" { // the only answer that is not JSON but lines of it
		return nil
	}
	if _, ok := r.wants(); !ok {
		return errFormat
	}
	if r.Method == "POST" || r.Method == "PUT" {
		typ, options, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if r.action.name == "search" {
			if typ != "application/x-www-form-urlencoded" {
				return &problem{http.StatusUnsupportedMediaType, "not-supported", "send application/x-www-form-urlencoded", nil}
			}
			return nil
		}
		if r.action.name == "import" {
			if typ != ndjson && typ != "application/ndjson" && typ != "application/x-ndjson" || r.Header.Get("Content-Encoding") != "" {
				return &problem{http.StatusUnsupportedMediaType, "not-supported", "send " + ndjson + ", not compressed", nil}
			}
			return nil
		}
		if r.isXML() {
			if charset := strings.ToLower(options["charset"]); charset != "" && charset != "utf-8" && charset != "us-ascii" {
				return &problem{http.StatusUnsupportedMediaType, "not-supported", "send XML in UTF-8", nil}
			}
		} else if typ != "application/fhir+json" && typ != "application/json" {
			return &problem{http.StatusUnsupportedMediaType, "not-supported", "send application/fhir+json or application/fhir+xml", nil}
		}
	}
	if r.Method == "PATCH" {
		if typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); typ != "application/json-patch+json" {
			return &problem{http.StatusUnsupportedMediaType, "not-supported", "send application/json-patch+json", nil}
		}
	}
	if r.Header.Get("If-None-Exist") != "" && r.action.name != "create" {
		return badRequest("not-supported", "If-None-Exist only works when a record is created with POST")
	}
	return nil
}

var (
	errFormat = &problem{http.StatusNotAcceptable, "not-supported", "the server writes application/fhir+json and application/fhir+xml", nil}
	errNotXML = &problem{http.StatusNotAcceptable, "not-supported", "this answer has something that XML can't show; ask for application/fhir+json", nil}
)

// isXML reports whether the body of the request is XML.
func (r *request) isXML() bool {
	typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return typ == "application/fhir+xml" || typ == "application/xml" || typ == "text/xml"
}

// format returns the _format that the caller named, in the address or in the body of a search.
func (r *request) format() string {
	if f := r.URL.Query().Get("_format"); f != "" {
		return f
	}
	if r.action.name == "search" {
		return r.form.Get("_format")
	}
	return ""
}

// wants reports whether the answer has to be XML, and whether the server has what the caller accepts.
// _format wins over the Accept header. Whoever accepts both the same gets the first one, and
// whoever doesn't say gets JSON.
func (r *request) wants() (xml, ok bool) {
	accept := r.format()
	if accept == "" {
		accept = strings.Join(r.Header.Values("Accept"), ",")
	}
	if accept == "" {
		return false, true
	}
	// A browser asks for web pages first, and shows JSON better than XML.
	browser := strings.Contains(accept, "text/html")
	best := 0.0
	for _, item := range strings.Split(accept, ",") {
		typ, options, _ := strings.Cut(item, ";")
		isXML := false
		switch strings.ToLower(strings.TrimSpace(typ)) {
		// In an address, "+" means a space, so "fhir json" is what a careless client sends.
		case "json", "text/json", "application/json", "application/fhir+json", "application/fhir json", "application/*", "*/*":
		case "xml", "text/xml", "application/xml", "application/fhir+xml", "application/fhir xml":
			if browser {
				continue
			}
			isXML = true
		default:
			continue
		}
		weight := 1.0
		for _, option := range strings.Split(options, ";") {
			if q, found := strings.CutPrefix(strings.ReplaceAll(strings.ToLower(option), " ", ""), "q="); found {
				if n, err := strconv.ParseFloat(q, 64); err == nil && n >= 0 && n <= 1 {
					weight = n
				}
			}
		}
		if weight > best {
			best, xml = weight, isXML
		}
	}
	return xml, best > 0
}

// asXML turns an answer that is FHIR JSON into XML.
func asXML(body []byte) ([]byte, error) {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var o fhir.Object
	if err := d.Decode(&o); err != nil {
		return nil, err
	}
	return fhir.WriteXML(o)
}

var etagPattern = regexp.MustCompile(`^(?:W/)?"([1-9][0-9]{0,17})"$`)

// parseETag reads a version number from a header such as W/"3".
func parseETag(s string) (int64, bool) {
	m := etagPattern.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	return n, err == nil
}

// ifMatch returns the version the caller expects to change, or nil if they didn't say.
func ifMatch(r *request) (*int64, error) {
	header := r.Header.Get("If-Match")
	if header == "" {
		return nil, nil
	}
	n, ok := parseETag(header)
	if !ok {
		return nil, &problem{http.StatusBadRequest, "invalid", `If-Match must be one version, such as W/"3"`, nil}
	}
	return &n, nil
}
