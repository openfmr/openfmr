package search

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openfmr/openfmr/internal/fhir"
)

// Limits on one request.
const (
	defaultCount = 20
	maxCount     = 100
	maxClauses   = 30
	maxValues    = 100
	maxIncludes  = 10
)

// Query is a search request that has been checked and understood.
type Query struct {
	Type      string
	Clauses   []Clause // all must match
	ByDate    bool     // sort by the promoted date; otherwise by last update
	Ascending bool
	Count     int
	Total     bool // the caller wants to know how many match
	OnlyTotal bool // and nothing else
	After     *Cursor
	Includes  []Include

	form url.Values
}

// Include asks for linked resources to be added to the results.
type Include struct {
	Param  *Param // the link
	Target string // for a forward link: only this type; empty means any
	Back   bool   // add the resources that link to the results, instead of those that results link to
}

// Types returns the resource types that an Include can add.
func (i Include) Types() []string {
	switch {
	case i.Back:
		return []string{i.Param.Type}
	case i.Target != "":
		return []string{i.Target}
	case len(i.Param.Targets) == 0:
		return fhir.Types
	}
	return i.Param.Targets
}

// Clause is one condition. It matches when any of its values does.
type Clause struct {
	Param   *Param
	Not     bool  // the :not modifier
	Missing *bool // the :missing modifier
	Values  []Value
}

// Value is one value to look for. Which fields are set depends on the kind of parameter.
type Value struct {
	Prefix Prefix // for dates and quantities

	System *string // token and quantity; nil means any, "" means none
	Code   string  // token code or quantity unit; empty means any

	Norm     string // string, prepared for matching
	Exact    string // string with :exact
	Contains bool   // string with :contains

	When             Range  // date
	Number, Min, Max Number // quantity: as given, and the range its precision implies

	RefType, RefID, URL string // reference; URL is also used for uri
}

// Prefix is a comparison, such as gt for "greater than".
type Prefix string

var prefixes = []Prefix{"eq", "ne", "gt", "lt", "ge", "le", "sa", "eb", "ap"}

// Cursor is a place in a list of results: just after the resource with this id.
type Cursor struct {
	ID  string
	Key string // the sort value as text; empty for a resource without a date
}

// Error explains what is wrong with a search request. It is safe to show to the caller.
type Error struct {
	Param       string
	Message     string
	Unsupported bool // the request may be valid FHIR, but this server can't do it
}

func (e *Error) Error() string { return e.Param + ": " + e.Message }

func bad(param, message string) error         { return &Error{param, message, false} }
func unsupported(param, message string) error { return &Error{param, message, true} }

// Parse understands a search request.
//
// Anything it does not know is an error. FHIR lets a server ignore unknown parameters,
// but that would return more records than were asked for, which is dangerous in health care.
func Parse(resourceType string, form url.Values, base string, zone *time.Location, now time.Time) (*Query, error) {
	q := &Query{Type: resourceType, ByDate: DateParam(resourceType) != nil, Count: defaultCount, form: form}

	names := make([]string, 0, len(form))
	for name := range form {
		names = append(names, name)
	}
	slices.Sort(names) // so that the same request always gives the same answer
	for _, name := range names {
		values := form[name]
		if known, err := q.control(name, values); err != nil {
			return nil, err
		} else if known {
			continue
		}
		for _, value := range values {
			c, err := parseClause(resourceType, name, value, base, zone, now)
			if err != nil {
				return nil, err
			}
			q.Clauses = append(q.Clauses, c)
		}
	}
	if len(q.Clauses) > maxClauses {
		return nil, unsupported("search", fmt.Sprintf("at most %d conditions are allowed", maxClauses))
	}
	return q, nil
}

// control handles the parameters that change the answer rather than select records.
func (q *Query) control(name string, values []string) (known bool, err error) {
	switch name {
	case "_include", "_revinclude": // may be repeated
		for _, v := range values {
			i, err := q.include(name, v)
			if err != nil {
				return true, err
			}
			q.Includes = append(q.Includes, i)
			if len(q.Includes) > maxIncludes {
				return true, unsupported(name, fmt.Sprintf("at most %d are allowed", maxIncludes))
			}
		}
		return true, nil
	case "_count", "_sort", "_total", "_summary", "_cursor", "_format", "_pretty":
	default:
		return false, nil
	}
	if len(values) != 1 {
		return true, bad(name, "may only be given once")
	}
	v := values[0]
	switch name {
	case "_count":
		n, err := strconv.ParseUint(v, 10, 31)
		if err != nil {
			return true, bad(name, "must be a whole number")
		}
		q.Count = min(int(n), maxCount)
		if n == 0 {
			q.Total, q.OnlyTotal = true, true
		}
	case "_sort":
		key, descending := strings.CutPrefix(v, "-")
		q.Ascending = !descending
		switch {
		case key == "_lastUpdated":
			q.ByDate = false
		case DateParam(q.Type) != nil && key == DateParam(q.Type).Code:
			q.ByDate = true
		case DateParam(q.Type) != nil:
			return true, unsupported(name, "must be one of: _lastUpdated, "+DateParam(q.Type).Code)
		default:
			return true, unsupported(name, "must be _lastUpdated")
		}
	case "_total":
		switch v {
		case "accurate", "estimate":
			q.Total = true
		case "none":
		default:
			return true, bad(name, "must be none, estimate or accurate")
		}
	case "_summary":
		switch v {
		case "count":
			q.Total, q.OnlyTotal = true, true
		case "false":
		default:
			return true, unsupported(name, "only count is supported")
		}
	case "_cursor":
		q.After, err = parseCursor(v)
	}
	return true, err
}

// include reads a value such as "Observation:patient" or "Observation:subject:Patient".
func (q *Query) include(name, value string) (Include, error) {
	parts := strings.Split(value, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return Include{}, bad(name, "must be a resource type and a parameter, such as Observation:patient")
	}
	i := Include{Param: Find(parts[0], parts[1]), Back: name == "_revinclude"}
	if i.Param == nil || i.Param.Kind != Reference {
		return i, unsupported(name, "there is no such link on this server; see /metadata")
	}
	if len(parts) == 3 {
		i.Target = parts[2]
	}
	possible := func(typ string) bool {
		return fhir.IsType(typ) && (len(i.Param.Targets) == 0 || slices.Contains(i.Param.Targets, typ))
	}
	switch {
	case i.Back && (!possible(q.Type) || i.Target != "" && i.Target != q.Type):
		return i, bad(name, "this link does not lead to "+q.Type)
	case !i.Back && i.Param.Type != q.Type:
		return i, bad(name, "must be a link from "+q.Type)
	case !i.Back && i.Target != "" && !possible(i.Target):
		return i, bad(name, "this link does not lead to that type")
	}
	return i, nil
}

func parseClause(resourceType, name, text, base string, zone *time.Location, now time.Time) (Clause, error) {
	code, modifier, _ := strings.Cut(name, ":")
	var p *Param
	switch code {
	case "_id":
		p = idParam
	case "_lastUpdated":
		p = lastUpdatedParam
	default:
		p = Find(resourceType, code)
	}
	if p == nil {
		if strings.Contains(name, ".") || code == "_has" {
			return Clause{}, unsupported(name, "searching through a linked record is not built yet")
		}
		return Clause{}, unsupported(name, "is not a search parameter of "+resourceType+" on this server; see /metadata")
	}
	c := Clause{Param: p}
	refType := ""
	switch {
	case modifier == "":
	case modifier == "missing" && p != idParam && p != lastUpdatedParam:
		if text != "true" && text != "false" {
			return c, bad(name, "must be true or false")
		}
		missing := text == "true"
		c.Missing = &missing
		return c, nil
	case modifier == "not" && p.Kind == Token:
		c.Not = true
	case (modifier == "exact" || modifier == "contains") && p.Kind == String:
	case p.Kind == Reference && fhir.IsResource(modifier) && (len(p.Targets) == 0 || slices.Contains(p.Targets, modifier)):
		refType = modifier
	default:
		return c, unsupported(name, "this modifier is not supported here")
	}

	parts := split(text, ',')
	if len(parts) > maxValues {
		return c, unsupported(name, fmt.Sprintf("at most %d values are allowed", maxValues))
	}
	for _, part := range parts {
		if part == "" {
			return c, bad(name, "has an empty value")
		}
		v, err := parseValue(p, modifier, refType, part, base, zone, now)
		if err != nil {
			var e *Error
			if errors.As(err, &e) {
				return c, err
			}
			return c, bad(name, err.Error())
		}
		c.Values = append(c.Values, v)
	}
	return c, nil
}

func parseValue(p *Param, modifier, refType, text, base string, zone *time.Location, now time.Time) (v Value, err error) {
	switch p.Kind {
	case Token:
		parts := split(text, '|')
		switch len(parts) {
		case 1:
			v.Code = unescape(parts[0])
		case 2:
			system := unescape(parts[0])
			v.System, v.Code = &system, unescape(parts[1])
			if system == "" && v.Code == "" {
				return v, errors.New("needs a code")
			}
		default:
			return v, errors.New("must be a code, or system|code")
		}
		if p.fold {
			v.Code = strings.ToLower(v.Code)
		}

	case String:
		v.Exact = unescape(text)
		v.Norm = Normalize(v.Exact)
		v.Contains = modifier == "contains"
		if v.Norm == "" {
			return v, errors.New("has nothing to search for")
		}
		if v.Norm != cut(v.Norm) {
			return v, fmt.Errorf("is longer than %d characters", MaxText)
		}
		if modifier != "exact" {
			v.Exact = ""
		}

	case Date:
		v.Prefix, text = prefix(text)
		// "+" means a space in a web address, and clients often forget to encode it.
		if v.When, err = ParseTime(strings.Replace(text, " ", "+", 1), zone); err != nil {
			return v, err
		}
		if v.Prefix == "ap" { // within a tenth of the time between then and now
			gap := (now.Sub(v.When.Low) / 10).Abs()
			v.When = Range{v.When.Low.Add(-gap), v.When.High.Add(gap)}
		}

	case Quantity, Numeric:
		v.Prefix, text = prefix(text)
		parts := split(text, '|')
		if len(parts) != 1 && (len(parts) != 3 || p.Kind == Numeric) {
			return v, errors.New("must be a number, or number|system|unit")
		}
		if v.Number, err = ParseNumber(parts[0]); err != nil {
			return v, err
		}
		offset := int64(5) // half of the last digit
		if v.Prefix == "ap" {
			offset = 0 // 10%
		}
		v.Min, v.Max = v.Number.around(offset)
		if len(parts) == 3 {
			v.Code = unescape(parts[2])
			if system := unescape(parts[1]); system != "" {
				v.System = &system
			}
			if v.Code == "" {
				return v, errors.New("needs a unit after the system")
			}
		}

	case Reference:
		text = unescape(text)
		if refType != "" && fhir.ValidID(text) {
			return Value{RefType: refType, RefID: text}, nil
		}
		r, ok := parseReference(text, base)
		if !ok {
			return v, errors.New("must be an id, Type/id or a full address")
		}
		if refType != "" && r.Type != refType {
			return v, errors.New("does not match the type in the modifier")
		}
		v.RefType, v.RefID, v.URL = r.Type, r.ID, r.URL
		if r.Type == "" && fhir.ValidID(text) {
			v.RefID, v.URL = text, ""
			if len(p.Targets) == 1 {
				v.RefType = p.Targets[0]
			}
		}

	case URI:
		v.URL = unescape(text)
	}
	if len(v.Code) > maxIndexed || v.System != nil && len(*v.System) > maxIndexed || p.Kind == URI && len(v.URL) > maxIndexed {
		return v, errors.New("is too long")
	}
	return v, nil
}

func prefix(s string) (Prefix, string) {
	for _, p := range prefixes {
		if rest, ok := strings.CutPrefix(s, string(p)); ok {
			return p, rest
		}
	}
	return "eq", s
}

// split divides s at sep, except where sep is escaped as in "a\,b". Escapes are kept.
func split(s string, sep byte) []string {
	var parts []string
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case sep:
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}

var unescaper = strings.NewReplacer(`\\`, `\`, `\,`, `,`, `\|`, `|`, `\$`, `$`)

func unescape(s string) string { return unescaper.Replace(s) }

// Link returns the request as the text after "?" in an address, continuing after c if it is given.
func (q *Query) Link(c *Cursor) string {
	form := url.Values{}
	for name, values := range q.form {
		if name != "_cursor" {
			form[name] = values
		}
	}
	if c != nil {
		form.Set("_cursor", c.String())
	} else if q.After != nil {
		form.Set("_cursor", q.After.String())
	}
	return form.Encode()
}

// String writes the cursor for use in an address. It is not secret and is not trusted:
// every page applies the whole search and the caller's rights again.
func (c *Cursor) String() string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.ID + " " + c.Key))
}

func parseCursor(s string) (*Cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	id, key, ok := strings.Cut(string(b), " ")
	if err != nil || !ok || !fhir.ValidID(id) {
		return nil, bad("_cursor", "is not valid; use the links in the previous answer")
	}
	if key != "" && key != "infinity" && key != "-infinity" {
		if _, err := time.Parse(time.RFC3339Nano, key); err != nil {
			return nil, bad("_cursor", "is not valid; use the links in the previous answer")
		}
	}
	return &Cursor{id, key}, nil
}
