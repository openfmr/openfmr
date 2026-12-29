package fhir

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// FHIRPath is the small language FHIR uses for its rules and search parameters, such as
//
//	name.where(use = 'official').given
//
// The value of an expression is always a list. This is the part of the language that the
// official FHIR R4 definitions use; Compile refuses anything else.
// See http://hl7.org/fhirpath/N1.

// Expression is a compiled FHIRPath expression. It can be used by several goroutines.
type Expression struct {
	source string
	root   node
}

func (x *Expression) String() string { return x.source }

// Item is one value found in a resource.
type Item struct {
	Type  string // the FHIR type, such as HumanName or dateTime
	Value any    // nil for a simple value that only has extensions
	extra any    // for a simple value: the object with its id and extensions

	System string // for a plain code, the code system that FHIR says it belongs to
}

// node is one part of an expression.
type node func(c *context, focus []Item) []Item

// context is what an expression may look at.
type context struct {
	root     *scope
	resource Item   // the resource that holds the value being checked; differs from root inside contained
	start    Item   // the value the expression started with
	this     []Item // $this
	steps    *int   // the work that is left

	// member says whether a code is in a value set, or nothing if that is not known.
	// It is nil outside profiles, where no rule asks for it.
	member func(it Item, valueSet string) []Item
}

// scope holds facts about one whole resource, so that they are worked out only once.
type scope struct {
	item      Item
	contained map[string]Object // by id
}

// maxSteps keeps a resource that was made to be slow from using a lot of time.
const maxSteps = 20_000_000

var errTooComplex = errors.New("the resource is too complex to check")

func newScope(typ string, o Object) *scope {
	s := &scope{item: Item{Type: typ, Value: o}, contained: map[string]Object{}}
	list, _ := o["contained"].([]any)
	for _, c := range list {
		if c, ok := c.(Object); ok {
			if id, ok := c["id"].(string); ok {
				s.contained[id] = c
			}
		}
	}
	return s
}

// Find returns the values of an expression in a resource.
func (x *Expression) Find(resourceType string, o Object) ([]Item, error) {
	s := newScope(resourceType, o)
	steps := maxSteps
	return x.run(&context{root: s, resource: s.item, steps: &steps}, s.item)
}

func (x *Expression) run(c *context, focus Item) (found []Item, err error) {
	defer func() {
		if r := recover(); r == errTooComplex {
			err = errTooComplex
		} else if r != nil {
			panic(r)
		}
	}()
	sub := *c
	sub.start, sub.this = focus, []Item{focus}
	return x.root(&sub, sub.this), nil
}

func (c *context) work(n int) {
	if *c.steps -= n + 1; *c.steps < 0 {
		panic(errTooComplex)
	}
}

func (c *context) with(this Item) *context {
	sub := *c
	sub.this = []Item{this}
	return &sub
}

// truth reads a list as yes or no. known is false when the answer can't be determined.
func truth(list []Item) (yes, known bool) {
	if len(list) != 1 {
		return false, false
	}
	if b, ok := list[0].Value.(bool); ok {
		return b, true
	}
	return true, true
}

func yesNo(b bool) []Item      { return []Item{{Type: "boolean", Value: b}} }
func number(n int) []Item      { return []Item{{Type: "integer", Value: json.Number(strconv.Itoa(n))}} }
func textItem(s string) []Item { return []Item{{Type: "string", Value: s}} }

func singleText(list []Item) (string, bool) {
	if len(list) != 1 {
		return "", false
	}
	s, ok := list[0].Value.(string)
	return s, ok
}

// child returns the values of one element.
func child(it Item, name string) []Item {
	o, ok := it.Value.(Object)
	if !ok {
		if o, ok = it.extra.(Object); !ok {
			return nil
		}
		it.Type = "Element"
	}
	d := definitions[it.Type]
	if d == nil {
		return nil
	}
	if names, ok := d.choices[name]; ok {
		var found []Item
		for _, n := range names {
			found = append(found, values(o, n, d.elements[n])...)
		}
		return found
	}
	e := d.elements[name]
	if e == nil {
		return nil
	}
	return values(o, name, e)
}

func values(o Object, name string, e *element) []Item {
	value, extra := o[name], o["_"+name]
	if value == nil && extra == nil {
		return nil
	}
	list, isList := value.([]any)
	extras, _ := extra.([]any)
	if !isList && !e.repeats {
		return []Item{e.item(value, extra)}
	}
	var found []Item
	for i := range max(len(list), len(extras)) {
		var v, x any
		if i < len(list) {
			v = list[i]
		}
		if i < len(extras) {
			x = extras[i]
		}
		if v != nil || x != nil {
			found = append(found, e.item(v, x))
		}
	}
	return found
}

func (e *element) item(value, extra any) Item {
	it := item(e.typ, value, extra)
	if code, ok := value.(string); ok && e.values != nil {
		it.System = e.values.systems[code]
	}
	return it
}

func item(typ string, value, extra any) Item {
	if typ == "Resource" {
		if o, ok := value.(Object); ok {
			typ, _ = o["resourceType"].(string)
		}
	}
	return Item{Type: typ, Value: value, extra: extra}
}

func children(c *context, it Item) []Item {
	o, ok := it.Value.(Object)
	if !ok {
		if o, ok = it.extra.(Object); !ok {
			return nil
		}
		it.Type = "Element"
	}
	d := definitions[it.Type]
	if d == nil {
		return nil
	}
	names := make([]string, 0, len(o))
	for name := range o {
		base := strings.TrimPrefix(name, "_")
		if d.elements[base] != nil && (base == name || o[base] == nil) {
			names = append(names, base)
		}
	}
	slices.Sort(names)
	var found []Item
	for _, name := range names {
		found = append(found, values(o, name, d.elements[name])...)
	}
	c.work(len(found))
	return found
}

func descendants(c *context, list []Item) []Item {
	var found []Item
	for _, it := range list {
		next := children(c, it)
		found = append(append(found, next...), descendants(c, next)...)
	}
	return found
}

// resolve finds what a reference points to. For a resource that is not inside this one only
// the type is known.
func resolve(c *context, it Item) (Item, bool) {
	s, ok := it.Value.(string)
	if o, isObject := it.Value.(Object); isObject {
		s, ok = o["reference"].(string)
		if t, hasType := o["type"].(string); !ok && hasType && IsResource(t) {
			return Item{Type: t, Value: Object{}}, true
		}
	}
	if !ok {
		return Item{}, false
	}
	if id, ok := strings.CutPrefix(s, "#"); ok {
		if id == "" {
			return c.root.item, true
		}
		if o := c.root.contained[id]; o != nil {
			return item("Resource", o, nil), true
		}
		return Item{}, false
	}
	if typ := ReferenceType(s); typ != "" {
		return Item{Type: typ, Value: Object{}}, true
	}
	return Item{}, false
}

// ReferenceType returns the resource type in a reference such as Patient/1 or
// https://example.org/fhir/Patient/1/_history/2, or "" if there is none.
func ReferenceType(s string) string {
	s, _, _ = strings.Cut(s, "/_history/")
	i := strings.LastIndexByte(s, '/')
	if i < 0 || !ValidID(s[i+1:]) {
		return ""
	}
	if typ := s[strings.LastIndexByte(s[:i], '/')+1 : i]; IsResource(typ) {
		return typ
	}
	return ""
}

// ---- Comparing ----

func isNumber(v any) (*big.Rat, bool) {
	n, ok := v.(json.Number)
	if !ok || checkNumber(string(n)) != nil {
		return nil, false
	}
	return new(big.Rat).SetString(string(n))
}

// equal compares two values. known is false if that depends on something that was not written
// down, such as whether 2026 and 2026-03 are the same.
func equal(a, b Item) (same, known bool) {
	if x, ok := isNumber(a.Value); ok {
		y, ok := isNumber(b.Value)
		return ok && x.Cmp(y) == 0, true
	}
	if isTime(a) && isTime(b) {
		if a.Value == b.Value {
			return true, true
		}
		order, known := compare(a, b)
		return order == 0, known
	}
	return reflect.DeepEqual(a.Value, b.Value), true
}

func isTime(it Item) bool { return it.Type == "date" || it.Type == "dateTime" || it.Type == "instant" }

func compare(a, b Item) (order int, known bool) {
	if x, ok := isNumber(a.Value); ok {
		y, ok := isNumber(b.Value)
		if !ok {
			return 0, false
		}
		return x.Cmp(y), true
	}
	s, okS := a.Value.(string)
	t, okT := b.Value.(string)
	if !okS || !okT {
		return 0, false
	}
	if !isTime(a) || !isTime(b) {
		return strings.Compare(s, t), true
	}
	aLow, aHigh, okA := span(s, strings.Contains(t, "T"))
	bLow, bHigh, okB := span(t, strings.Contains(s, "T"))
	switch {
	case !okA || !okB:
		return 0, false
	case aHigh.Before(bLow):
		return -1, true
	case bHigh.Before(aLow):
		return 1, true
	case aLow.Equal(bLow) && aHigh.Equal(bHigh) && strings.Contains(s, "T") == strings.Contains(t, "T"):
		return 0, true
	}
	return 0, false
}

// span returns the first and last moment that a date or time can mean. Without a time zone, a
// date can start and end at different moments around the world.
func span(s string, withZone bool) (low, high time.Time, ok bool) {
	if strings.Contains(s, "T") {
		t, err := time.Parse(time.RFC3339Nano, s)
		return t, t, err == nil
	}
	for layout, length := range map[string][3]int{"2006": {1, 0, 0}, "2006-01": {0, 1, 0}, time.DateOnly: {0, 0, 1}} {
		if t, err := time.Parse(layout, s); err == nil {
			low, high = t, t.AddDate(length[0], length[1], length[2]).Add(-1)
			if withZone {
				low, high = low.Add(-14*time.Hour), high.Add(12*time.Hour)
			}
			return low, high, true
		}
	}
	return low, high, false
}

func contains(c *context, list []Item, it Item) bool {
	c.work(len(list))
	return slices.ContainsFunc(list, func(other Item) bool {
		same, known := equal(it, other)
		return same && known
	})
}

func distinct(c *context, list []Item) []Item {
	var found []Item
	simple := map[any]bool{} // text and numbers, which are the usual case, without comparing each pair
	for _, it := range list {
		if s, ok := it.Value.(string); ok && !isTime(it) {
			if simple[s] {
				continue
			}
			simple[s] = true
		} else if contains(c, found, it) {
			continue
		}
		found = append(found, it)
	}
	return found
}

// ---- Reading expressions ----

// Compile reads a FHIRPath expression.
func Compile(source string) (x *Expression, err error) {
	p := &pathParser{}
	if err := p.split(source); err != nil {
		return nil, fmt.Errorf("%w in %q", err, source)
	}
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(syntaxError)
			if !ok {
				panic(r)
			}
			x, err = nil, fmt.Errorf("%s in %q", string(e), source)
		}
	}()
	root := p.expression(0)
	if p.peek().text != "" {
		panic(syntaxError("unexpected " + p.peek().text))
	}
	return &Expression{source, root}, nil
}

type syntaxError string

type token struct {
	kind byte // n name, s text, 0 number, or o for anything else
	text string
}

type pathParser struct {
	tokens []token
	next   int
}

func (p *pathParser) split(s string) error {
	for s != "" {
		r, size := utf8.DecodeRuneInString(s)
		switch {
		case unicode.IsSpace(r):
			s = s[size:]
		case r == '\'' || r == '`':
			end := 1
			for ; end < len(s) && s[end] != byte(r); end++ {
				if s[end] == '\\' {
					end++
				}
			}
			if end >= len(s) {
				return errors.New("text without an end")
			}
			kind := byte('s')
			if r == '`' {
				kind = 'n'
			}
			p.tokens = append(p.tokens, token{kind, unescapeText(s[1:end])})
			s = s[end+1:]
		case unicode.IsDigit(r):
			end := strings.IndexFunc(s, func(r rune) bool { return !unicode.IsDigit(r) })
			if end < 0 {
				end = len(s)
			}
			p.tokens = append(p.tokens, token{'0', s[:end]})
			s = s[end:]
		case r == '$' || r == '%' || r == '_' || unicode.IsLetter(r):
			end := strings.IndexFunc(s[1:], func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) })
			if end < 0 {
				end = len(s) - 1
			}
			p.tokens = append(p.tokens, token{'n', s[:end+1]})
			s = s[end+1:]
		default:
			n := size
			if len(s) > 1 && slices.Contains([]string{"!=", "<=", ">="}, s[:2]) {
				n = 2
			}
			p.tokens = append(p.tokens, token{'o', s[:n]})
			s = s[n:]
		}
	}
	return nil
}

var textEscapes = strings.NewReplacer(`\\`, `\`, `\'`, `'`, `\"`, `"`, "\\`", "`", `\/`, `/`, `\r`, "\r", `\n`, "\n", `\t`, "\t")

func unescapeText(s string) string { return textEscapes.Replace(s) }

func (p *pathParser) peek() token {
	if p.next < len(p.tokens) {
		return p.tokens[p.next]
	}
	return token{}
}

func (p *pathParser) take() token {
	t := p.peek()
	p.next++
	return t
}

func (p *pathParser) accept(text string) bool {
	if t := p.peek(); t.text == text && t.kind != 's' {
		p.next++
		return true
	}
	return false
}

func (p *pathParser) expect(text string) {
	if !p.accept(text) {
		panic(syntaxError("expected " + text + " before " + strconv.Quote(p.peek().text)))
	}
}

// strength says which operators go first. A higher number holds its sides together more tightly.
var strength = map[string]int{
	"implies": 1, "or": 2, "xor": 2, "and": 3, "in": 4, "contains": 4, "=": 5, "!=": 5,
	"<": 6, ">": 6, "<=": 6, ">=": 6, "|": 7, "is": 8, "as": 8, "&": 9, "+": 9, "-": 9,
	"*": 10, "div": 10, "mod": 10,
}

func (p *pathParser) expression(above int) node {
	left := p.path()
	for {
		op := p.peek()
		n := strength[op.text]
		if op.kind == 's' || n <= above {
			return left
		}
		p.next++
		if op.text == "is" || op.text == "as" {
			left = typeTest(op.text, left, p.typeName())
			continue
		}
		left = binary(op.text, left, p.expression(n))
	}
}

func (p *pathParser) typeName() string {
	t := p.take()
	if t.kind != 'n' {
		panic(syntaxError("expected a type"))
	}
	if t.text == "FHIR" || t.text == "System" {
		p.expect(".")
		t = p.take()
	}
	// The language has its own names for simple types, such as Boolean for boolean.
	if simple := strings.ToLower(t.text[:1]) + t.text[1:]; primitives[simple] != nil {
		return simple
	}
	if !unicode.IsUpper(rune(t.text[0])) {
		panic(syntaxError("unknown type " + t.text))
	}
	return t.text
}

func (p *pathParser) path() node {
	left := p.term()
	for {
		switch {
		case p.accept("."):
			left = then(left, p.step(false))
		case p.accept("["):
			t := p.take()
			i, err := strconv.Atoi(t.text)
			if t.kind != '0' || err != nil {
				panic(syntaxError("expected a number in brackets"))
			}
			p.expect("]")
			list := left
			left = func(c *context, focus []Item) []Item {
				if found := list(c, focus); i < len(found) {
					return found[i : i+1]
				}
				return nil
			}
		default:
			return left
		}
	}
}

func then(first, second node) node {
	return func(c *context, focus []Item) []Item { return second(c, first(c, focus)) }
}

func constant(list []Item) node {
	return func(*context, []Item) []Item { return list }
}

func (p *pathParser) term() node {
	switch t := p.peek(); {
	case t.kind == 's':
		p.next++
		return constant(textItem(t.text))
	case t.kind == '0':
		p.next++
		return constant([]Item{{Type: "integer", Value: json.Number(t.text)}})
	case p.accept("("):
		x := p.expression(0)
		p.expect(")")
		return x
	case p.accept("{"):
		p.expect("}")
		return constant(nil)
	case p.accept("$this"):
		return func(c *context, _ []Item) []Item { return c.this }
	case p.accept("%resource"):
		return func(c *context, _ []Item) []Item { return []Item{c.resource} }
	case p.accept("%context"):
		return func(c *context, _ []Item) []Item { return []Item{c.start} }
	case p.accept("%rootResource"):
		return func(c *context, _ []Item) []Item { return []Item{c.root.item} }
	case p.accept("%ucum"):
		return constant(textItem("http://unitsofmeasure.org"))
	case p.accept("true"):
		return constant(yesNo(true))
	case p.accept("false"):
		return constant(yesNo(false))
	case t.kind == 'n':
		return p.step(true)
	}
	panic(syntaxError("unexpected " + strconv.Quote(p.peek().text)))
}

// step reads one name after a dot, or at the start of a path.
func (p *pathParser) step(first bool) node {
	t := p.take()
	if t.kind != 'n' || t.text[0] == '$' || t.text[0] == '%' {
		panic(syntaxError("expected a name before " + strconv.Quote(t.text)))
	}
	if p.accept("(") {
		return p.function(t.text)
	}
	name := t.text
	return func(c *context, focus []Item) []Item {
		var found []Item
		for _, it := range focus {
			// A path may start with the type it is about, as in Patient.name.
			if first && unicode.IsUpper(rune(name[0])) {
				if isA(it.Type, name) {
					found = append(found, it)
				}
				continue
			}
			found = append(found, child(it, name)...)
		}
		c.work(len(focus) + len(found))
		return found
	}
}

// ---- Operators ----

func binary(op string, left, right node) node {
	return func(c *context, focus []Item) []Item {
		a := left(c, focus)
		switch op {
		case "and", "or", "implies", "xor":
			return logic(op, a, func() []Item { return right(c, focus) })
		}
		b := right(c, focus)
		c.work(len(a) + len(b))
		switch op {
		case "|":
			return distinct(c, append(slices.Clone(a), b...))
		case "&":
			x, _ := singleText(a)
			y, _ := singleText(b)
			return textItem(x + y)
		case "in", "contains":
			if op == "contains" {
				a, b = b, a
			}
			if len(a) != 1 {
				return nil
			}
			return yesNo(contains(c, b, a[0]))
		case "=", "!=":
			if len(a) == 0 || len(b) == 0 {
				return nil
			}
			same := len(a) == len(b)
			for i := 0; same && i < len(a); i++ {
				var known bool
				if same, known = equal(a[i], b[i]); !known {
					return nil
				}
			}
			return yesNo(same == (op == "="))
		}
		if len(a) != 1 || len(b) != 1 {
			return nil
		}
		switch op {
		case "+", "-", "*", "div", "mod": // whole numbers only, which is enough for counts and check digits
			x, okX := smallNumber(a[0].Value)
			y, okY := smallNumber(b[0].Value)
			if !okX || !okY || y == 0 && (op == "div" || op == "mod") {
				return nil
			}
			switch op {
			case "+":
				x += y
			case "-":
				x -= y
			case "*":
				x *= y
			case "div":
				x /= y
			case "mod":
				x %= y
			}
			return number(x)
		}
		order, known := compare(a[0], b[0])
		if !known {
			return nil
		}
		switch op {
		case "<":
			return yesNo(order < 0)
		case ">":
			return yesNo(order > 0)
		case "<=":
			return yesNo(order <= 0)
		}
		return yesNo(order >= 0)
	}
}

// smallNumber returns a whole number that is small enough to calculate with.
func smallNumber(v any) (int, bool) {
	n, ok := isNumber(v)
	if !ok || !n.IsInt() || !n.Num().IsInt64() {
		return 0, false
	}
	i := n.Num().Int64()
	return int(i), i > -1<<31 && i < 1<<31
}

// logic works with three answers: yes, no, and not known, which is an empty list.
func logic(op string, a []Item, right func() []Item) []Item {
	yes, known := truth(a)
	switch {
	case op == "and" && known && !yes:
		return yesNo(false)
	case op == "or" && known && yes, op == "implies" && known && !yes:
		return yesNo(true)
	}
	yesB, knownB := truth(right())
	switch {
	case op == "and" && knownB && !yesB:
		return yesNo(false)
	case (op == "or" || op == "implies") && knownB && yesB:
		return yesNo(true)
	case !known || !knownB:
		return nil
	case op == "xor":
		return yesNo(yes != yesB)
	}
	// Both are known, and neither side settled it.
	return yesNo(op == "and")
}

func typeTest(op string, left node, typ string) node {
	return func(c *context, focus []Item) []Item {
		list := left(c, focus)
		if op == "is" {
			if len(list) != 1 {
				return nil
			}
			return yesNo(isA(list[0].Type, typ))
		}
		return filterType(list, typ)
	}
}

func filterType(list []Item, typ string) []Item {
	var found []Item
	for _, it := range list {
		if isA(it.Type, typ) {
			found = append(found, it)
		}
	}
	return found
}

// ---- Functions ----

// functions lists each supported function with the fewest and most arguments it takes.
var functions = map[string][2]int{
	"exists": {0, 1}, "empty": {0, 0}, "count": {0, 0}, "not": {0, 0}, "where": {1, 1}, "all": {1, 1},
	"select": {1, 1}, "first": {0, 0}, "tail": {0, 0}, "isDistinct": {0, 0}, "children": {0, 0},
	"descendants": {0, 0}, "hasValue": {0, 0}, "resolve": {0, 0}, "trace": {1, 2}, "htmlChecks": {0, 0},
	"iif": {2, 3}, "combine": {1, 1}, "intersect": {1, 1}, "startsWith": {1, 1}, "contains": {1, 1},
	"matches": {1, 1}, "replaceMatches": {2, 2}, "substring": {1, 2}, "toInteger": {0, 0}, "toString": {0, 0},
	"length": {0, 0}, "endsWith": {1, 1}, "single": {0, 0}, "last": {0, 0}, "distinct": {0, 0}, "extension": {1, 1}, "memberOf": {1, 1},
}

func (p *pathParser) function(name string) node {
	if name == "is" || name == "as" || name == "ofType" {
		typ := p.typeName()
		p.expect(")")
		if name == "is" {
			return typeTest("is", func(_ *context, focus []Item) []Item { return focus }, typ)
		}
		return func(c *context, focus []Item) []Item { c.work(len(focus)); return filterType(focus, typ) }
	}
	limits, ok := functions[name]
	if !ok {
		panic(syntaxError("unknown function " + name))
	}
	var args []node
	for !p.accept(")") {
		if len(args) > 0 {
			p.expect(",")
		}
		args = append(args, p.expression(0))
	}
	if len(args) < limits[0] || len(args) > limits[1] {
		panic(syntaxError("wrong number of arguments for " + name))
	}
	return func(c *context, focus []Item) []Item {
		c.work(len(focus))
		return call(name, c, focus, args)
	}
}

func call(name string, c *context, focus []Item, args []node) []Item {
	// each evaluates the first argument for one item.
	each := func(it Item) []Item { return args[0](c.with(it), []Item{it}) }
	where := func() (found []Item) {
		for _, it := range focus {
			if yes, known := truth(each(it)); yes && known {
				found = append(found, it)
			}
		}
		return found
	}
	arg := func(i int) []Item { return args[i](c, c.this) }

	switch name {
	case "exists":
		if len(args) == 1 {
			focus = where()
		}
		return yesNo(len(focus) > 0)
	case "empty":
		return yesNo(len(focus) == 0)
	case "count":
		return number(len(focus))
	case "not":
		yes, known := truth(focus)
		if !known {
			return nil
		}
		return yesNo(!yes)
	case "where":
		return where()
	case "all":
		for _, it := range focus {
			if yes, known := truth(each(it)); known && !yes {
				return yesNo(false)
			}
		}
		return yesNo(true)
	case "select":
		var found []Item
		for _, it := range focus {
			found = append(found, each(it)...)
		}
		return found
	case "first":
		return focus[:min(1, len(focus))]
	case "tail":
		return focus[min(1, len(focus)):]
	case "last":
		return focus[max(0, len(focus)-1):]
	case "single": // more than one is an error in FHIRPath, so nothing can be decided
		if len(focus) != 1 {
			return nil
		}
		return focus
	case "distinct":
		return distinct(c, focus)
	case "extension":
		url, ok := singleText(arg(0))
		var found []Item
		for _, it := range focus {
			for _, x := range child(it, "extension") {
				if o, _ := x.Value.(Object); ok && o["url"] == url {
					found = append(found, x)
				}
			}
		}
		return found
	case "memberOf":
		url, ok := singleText(arg(0))
		if !ok || len(focus) != 1 || c.member == nil {
			return nil
		}
		return c.member(focus[0], url)
	case "isDistinct":
		return yesNo(len(distinct(c, focus)) == len(focus))
	case "children":
		var found []Item
		for _, it := range focus {
			found = append(found, children(c, it)...)
		}
		return found
	case "descendants":
		return descendants(c, focus)
	case "hasValue":
		return yesNo(len(focus) == 1 && focus[0].Value != nil && primitives[focus[0].Type] != nil)
	case "resolve":
		var found []Item
		for _, it := range focus {
			if r, ok := resolve(c, it); ok {
				found = append(found, r)
			}
		}
		return found
	case "trace":
		return focus
	case "htmlChecks":
		return yesNo(true) // done by the xhtml type
	case "iif":
		if yes, _ := truth(args[0](c, focus)); yes {
			return args[1](c, focus)
		} else if len(args) == 3 {
			return args[2](c, focus)
		}
		return nil
	case "combine":
		return append(slices.Clone(focus), arg(0)...)
	case "intersect":
		other := arg(0)
		var found []Item
		for _, it := range distinct(c, focus) {
			if contains(c, other, it) {
				found = append(found, it)
			}
		}
		return found
	}

	// The rest work on one piece of text.
	if len(focus) != 1 {
		return nil
	}
	if name == "toString" {
		if o := focus[0].Value; o != nil {
			return textItem(fmt.Sprint(o))
		}
		return nil
	}
	s, ok := singleText(focus)
	if n, isNumber := focus[0].Value.(json.Number); isNumber && name == "toInteger" {
		s, ok = string(n), true
	}
	if !ok {
		return nil
	}
	c.work(len(s))
	switch name {
	case "length":
		return number(utf8.RuneCountInString(s))
	case "toInteger":
		n, err := strconv.ParseInt(s, 10, 32)
		if err != nil {
			return nil
		}
		return number(int(n))
	case "substring":
		start, okStart := isNumber(first(arg(0)))
		if !okStart || !start.IsInt() {
			return nil
		}
		letters := []rune(s)
		from := int(start.Num().Int64())
		if from < 0 || from >= len(letters) {
			return nil
		}
		letters = letters[from:]
		if len(args) == 2 {
			if n, ok := isNumber(first(arg(1))); ok && n.IsInt() && n.Sign() >= 0 {
				letters = letters[:min(int(n.Num().Int64()), len(letters))]
			}
		}
		return textItem(string(letters))
	}
	t, ok := singleText(arg(0))
	if !ok {
		return nil
	}
	switch name {
	case "startsWith":
		return yesNo(strings.HasPrefix(s, t))
	case "endsWith":
		return yesNo(strings.HasSuffix(s, t))
	case "contains":
		return yesNo(strings.Contains(s, t))
	case "matches": // in FHIR R4 the whole text must match
		re := compiled(`^(?:` + t + `)$`)
		if re == nil {
			return nil
		}
		return yesNo(re.MatchString(s))
	case "replaceMatches":
		with, ok := singleText(arg(1))
		re := compiled(t)
		if re == nil || !ok {
			return nil
		}
		return textItem(re.ReplaceAllString(s, with))
	}
	panic("function " + name + " is listed but not written")
}

func first(list []Item) any {
	if len(list) == 0 {
		return nil
	}
	return list[0].Value
}
