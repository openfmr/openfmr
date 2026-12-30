package fhir

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// CoreProfiles is where the addresses of FHIR's own profiles start. The one of Patient ends in "Patient".
const CoreProfiles = "http://hl7.org/fhir/StructureDefinition/"

const coreValueSets = "http://hl7.org/fhir/ValueSet/"

// Profile is a StructureDefinition from a FHIR package: more rules for one type.
// It can be used by several goroutines.
type Profile struct {
	URL     string
	Type    string // such as Patient or Extension
	root    *profileNode
	problem string // why it can't be checked
}

// profileNode is one element of a profile, or one slice of an element.
type profileNode struct {
	name     string // such as "identifier" or "value[x]"
	slice    string // the name of the slice, or ""
	min, max int    // max is -1 when there is no limit
	types    []profileType
	fixed    any // the value must be the same
	pattern  any // the value must have at least this
	length   int
	low      any // the lowest and highest value
	high     any
	binding  *binding
	rules    []profileRule
	children []*profileNode
	same     string // the element that this one has the children of

	slicing *slicing
	slices  []*profileNode
}

type profileType struct {
	code     string
	profiles []string // the value must follow one of these
	targets  []string // what a reference points to must follow one of these
}

type binding struct{ strength, valueSet string }

type profileRule struct {
	rule
	warning bool
	problem string // why it can't be checked
}

type slicing struct {
	discriminators []discriminator
	closed         bool
	ordered        bool
}

type discriminator struct{ kind, path string }

// coreRules are the names of rules that the base check covers, or that are only advice.
var coreRules = map[string]bool{"dom-3": true, "dom-6": true, "ref-1": true}

// ReadProfile reads a StructureDefinition. One that can't be used gives a profile that says so.
func ReadProfile(content []byte) *Profile {
	p, err := readProfile(content)
	if err != nil {
		return &Profile{problem: "it can't be read"}
	}
	return p
}

func readProfile(content []byte) (*Profile, error) {
	o, err := Parse(content)
	if err != nil {
		return nil, err
	}
	p := &Profile{}
	p.URL, _ = o["url"].(string)
	p.Type, _ = o["type"].(string)
	snapshot, _ := o["snapshot"].(Object)
	list := objects(snapshot["element"])
	if len(list) == 0 {
		p.problem = "it was published without a snapshot"
		return p, nil
	}
	byID := map[string]*profileNode{}
	var open []*profileNode // the element that was read last at each depth
	for i, e := range list {
		n, err := readNode(e)
		if err != nil {
			return nil, err
		}
		path, _ := e["path"].(string)
		depth := strings.Count(path, ".")
		if i == 0 && depth != 0 || i > 0 && depth == 0 || depth > len(open) {
			return nil, errors.New("the elements of the snapshot are not in order")
		}
		n.name = path[strings.LastIndexByte(path, '.')+1:]
		if i == 0 {
			p.root = n
		} else {
			parent := open[depth-1]
			siblings := parent.children
			var whole *profileNode
			if len(siblings) > 0 && siblings[len(siblings)-1].name == n.name {
				whole = siblings[len(siblings)-1]
			}
			switch {
			case n.slice != "" && whole != nil:
				whole.slices = append(whole.slices, n)
			default:
				parent.children = append(parent.children, n)
			}
		}
		if id, ok := e["id"].(string); ok {
			byID["#"+id] = n
		}
		open = append(open[:depth], n)
	}
	for _, n := range byID {
		if from := byID[n.same]; from != nil && len(n.children) == 0 {
			n.children = from.children
		}
	}
	return p, nil
}

func readNode(e Object) (*profileNode, error) {
	n := &profileNode{max: -1}
	n.slice, _ = e["sliceName"].(string)
	n.same, _ = e["contentReference"].(string)
	if i := strings.IndexByte(n.same, '#'); i > 0 {
		n.same = n.same[i:]
	}
	n.min = whole(e["min"], 0)
	n.length = whole(e["maxLength"], 0)
	if s, _ := e["max"].(string); s != "*" && s != "" {
		var err error
		if n.max, err = strconv.Atoi(s); err != nil {
			return nil, errors.New("an element has a max that is not a number")
		}
	}
	for name, value := range e {
		switch {
		case strings.HasPrefix(name, "fixed"):
			n.fixed = value
		case strings.HasPrefix(name, "pattern"):
			n.pattern = value
		case strings.HasPrefix(name, "minValue"):
			n.low = value
		case strings.HasPrefix(name, "maxValue"):
			n.high = value
		}
	}
	for _, t := range objects(e["type"]) {
		code, _ := t["code"].(string)
		// http://hl7.org/fhirpath/System.String is how FHIR writes the type of an id.
		n.types = append(n.types, profileType{code, texts(t["profile"]), texts(t["targetProfile"])})
	}
	if b, ok := e["binding"].(Object); ok {
		strength, _ := b["strength"].(string)
		set, _ := b["valueSet"].(string)
		if set != "" && (strength == "required" || strength == "extensible") {
			n.binding = &binding{strength, set}
		}
	}
	for _, c := range objects(e["constraint"]) {
		key, _ := c["key"].(string)
		source, _ := c["source"].(string)
		name, isCore := strings.CutPrefix(source, CoreProfiles)
		// A package can use the name of a FHIR rule for one of its own, but then it is the source.
		if isCore && definitions[name] != nil || source == "" && coreRules[key] {
			continue
		}
		r := profileRule{rule: rule{key: key}, warning: c["severity"] == "warning"}
		r.human, _ = c["human"].(string)
		text, _ := c["expression"].(string)
		var err error
		if r.expression, err = Compile(text); err != nil {
			r.problem = "its expression uses a part of FHIRPath that is not supported"
		}
		n.rules = append(n.rules, r)
	}
	if s, ok := e["slicing"].(Object); ok {
		n.slicing = &slicing{closed: s["rules"] == "closed", ordered: s["ordered"] == true}
		for _, d := range objects(s["discriminator"]) {
			kind, _ := d["type"].(string)
			path, _ := d["path"].(string)
			n.slicing.discriminators = append(n.slicing.discriminators, discriminator{kind, path})
		}
	}
	return n, nil
}

func objects(v any) (found []Object) {
	list, _ := v.([]any)
	for _, item := range list {
		if o, ok := item.(Object); ok {
			found = append(found, o)
		}
	}
	return found
}

func texts(v any) (found []string) {
	list, _ := v.([]any)
	for _, item := range list {
		if s, ok := item.(string); ok {
			found = append(found, s)
		}
	}
	return found
}

func whole(v any, missing int) int {
	if n, ok := v.(interface{ Int64() (int64, error) }); ok {
		if i, err := n.Int64(); err == nil && i >= 0 && i < 1<<31 {
			return int(i)
		}
	}
	return missing
}

// ---- Checking ----

// Level says how serious a [Finding] is.
type Level int

const (
	Broken    Level = iota // a rule is broken
	Advice                 // the profile only advises this
	Unchecked              // it could not be checked, so nobody knows
)

// Finding is what a profile says about a resource.
type Finding struct {
	Level Level
	Issue
}

// Library finds what profiles refer to. It returns nil for what it does not have.
type Library interface {
	Profile(url string) (*Profile, error)
	ValueSet(url string) (*ValueSet, error)
	CodeSystem(url string) (*CodeSystem, error)
}

// Terminology answers questions about codes that are not in a [Library]. It must not guess: Unknown
// is always allowed.
type Terminology interface {
	Ask(Question) Answer
}

// Question is what is asked about a code. Exactly one of ValueSet and Parent may be set.
type Question struct {
	System, Code string
	ValueSet     string // is the code in this value set?
	Parent       string // is the code a narrower meaning of this one?
	// With neither: does the code exist?
}

// Answer is what is known about a code.
type Answer = answer

// The answers to a [Question].
const (
	No      = no
	Unknown = unknown
	Yes     = yes
)

// CheckProfiles checks a resource that [Validate] found no problems in, or what [Sound] left of it. It uses the profiles in
// urls, and those that the resource and the ones inside it name in meta.profile. An error means that
// the library failed. terms may be nil.
func CheckProfiles(o Object, urls []string, library Library, terms Terminology) ([]Finding, error) {
	steps := maxSteps
	c := &checker{library: library, terms: terms, steps: &steps, findings: &[]Finding{}, seen: map[string]bool{}, entries: map[string]Object{}, looked: map[string]bool{}, stored: map[Question]answer{}, together: map[string]bool{}, whole: o}
	typ, _ := o["resourceType"].(string)
	if typ == "Bundle" {
		for _, e := range objects(o["entry"]) {
			resource, _ := e["resource"].(Object)
			if url, ok := e["fullUrl"].(string); ok && resource != nil {
				c.entries[url] = resource
			}
		}
	}
	claims := Claims(o)
	slices.Sort(claims)
	if len(slices.Compact(claims)) > maxClaims {
		c.add(Broken, TooMany, typ, fmt.Sprintf("names more than %d different profiles", maxClaims))
		return *c.findings, nil
	}
	c.resource(place{Item{Type: typ, Value: o}, typ}, urls)
	if *c.steps < 0 {
		c.add(Broken, TooComplex, typ, errTooComplex.Error())
	}
	found := *c.findings
	slices.SortStableFunc(found, func(a, b Finding) int { return int(a.Level) - int(b.Level) })
	return found, c.err
}

// Claims returns the profiles that a resource and those inside it say they follow, without FHIR's own.
func Claims(o Object) (urls []string) {
	typ, _ := o["resourceType"].(string)
	meta, _ := o["meta"].(Object)
	for _, url := range texts(meta["profile"]) {
		if !IsCoreProfile(typ, url) {
			urls = append(urls, url)
		}
	}
	for _, r := range objects(o["contained"]) {
		urls = append(urls, Claims(r)...)
	}
	for _, e := range objects(o["entry"]) {
		if r, ok := e["resource"].(Object); ok {
			urls = append(urls, Claims(r)...)
		}
	}
	return urls
}

// IsCoreProfile reports whether url is FHIR's own definition of a type.
func IsCoreProfile(typ, url string) bool {
	url, version, versioned := strings.Cut(url, "|")
	return url == CoreProfiles+typ && (!versioned || version == "4.0.1")
}

// place is a value and where it is.
type place struct {
	Item
	path string
}

type checker struct {
	library  Library
	terms    Terminology // or nil
	findings *[]Finding
	seen     map[string]bool // so that the same thing is not reported as unchecked many times
	steps    *int
	err      error
	depth    int
	entries  map[string]Object   // of a Bundle, by fullUrl
	looked   map[string]bool     // addresses of extensions and code systems
	stored   map[Question]answer // about codes that are not in memory
	asked    int                 // how many of them one by one
	together map[string]bool     // code systems whose codes in this resource were looked up together
	whole    Object              // the resource that is checked

	scope   *scope
	current Item
	base    string // the fullUrl of the entry
}

const (
	maxFindings     = 500
	maxProfileDepth = 60
	maxClaims       = 100 // each unknown one costs a query
	maxLookUps      = 200
)

func (c *checker) add(level Level, code Code, path, message string) {
	c.report(Finding{level, Issue{Code: code, Path: path, Message: message}})
}

var modifier = regexp.MustCompile(`\.modifierExtension\[[0-9]+\]$`)

// InModifier reports whether the problem is about a modifierExtension. It can change the meaning of what
// it is in, such as "this did not happen", so a program must not ignore one that it doesn't know.
func (i Issue) InModifier() bool { return modifier.MatchString(i.Path) }

// HasModifiers reports whether there is a modifierExtension in a resource.
func HasModifiers(v any) bool {
	switch v := v.(type) {
	case Object:
		for name, item := range v {
			if name == "modifierExtension" || HasModifiers(item) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, HasModifiers)
	}
	return false
}

func (c *checker) report(f Finding) {
	if f.Code == UnknownExt && slices.ContainsFunc(*c.findings, func(g Finding) bool { return g.Code == f.Code && g.Path == f.Path }) {
		return // a profile can name it with a version, and the resource without
	}
	if f.Level == Unchecked {
		key := f.Message
		if f.InModifier() {
			key = f.Path + " " + key // each one matters
		}
		if c.seen[key] {
			return
		}
		c.seen[key] = true
	}
	// An extension can be reached both through a profile and by itself.
	if len(*c.findings) < maxFindings && !slices.Contains(*c.findings, f) {
		*c.findings = append(*c.findings, f)
	}
}

// resource checks a whole resource and those inside it.
func (c *checker) resource(p place, more []string) {
	o, _ := p.Value.(Object)
	outer := *c
	c.scope, c.current = newScope(p.Type, o), p.Item
	c.claims(p, more)
	c.everywhere(p)
	for i, r := range objects(o["contained"]) {
		typ, _ := r["resourceType"].(string)
		inside := place{Item{Type: typ, Value: r}, fmt.Sprintf("%s.contained[%d]", p.path, i)}
		c.current = inside.Item
		c.claims(inside, nil)
	}
	for i, e := range objects(o["entry"]) {
		if r, ok := e["resource"].(Object); ok && p.Type == "Bundle" {
			typ, _ := r["resourceType"].(string)
			c.base, _ = e["fullUrl"].(string)
			c.resource(place{Item{Type: typ, Value: r}, fmt.Sprintf("%s.entry[%d].resource", p.path, i)}, nil)
		}
	}
	c.scope, c.current, c.base = outer.scope, outer.current, outer.base
}

// everywhere checks what holds whether or not a profile mentions it: extensions follow their own
// definitions, and codes exist in the code systems that are known.
func (c *checker) everywhere(p place) {
	if *c.steps--; *c.steps < 0 || c.err != nil {
		return
	}
	o, isObject := p.Value.(Object)
	switch url, _ := o["url"].(string); {
	case p.Type == "Extension" && (strings.Contains(url, ":") || modifier.MatchString(p.path)) && c.mayLookUp(p, url):
		c.profile(p, url)
	case p.Type == "Coding":
		c.known(p, o)
	}
	names := []string{"extension"} // all that a simple value can have
	if isObject {
		names = names[:0]
		for name := range o {
			base := strings.TrimPrefix(name, "_")
			if base == name || o[base] == nil {
				names = append(names, base)
			}
		}
		slices.Sort(names)
	}
	for _, name := range names {
		if p.Type == "Bundle.entry" && name == "resource" {
			continue // checked on its own
		}
		for _, child := range places(p, name) {
			c.everywhere(child)
		}
	}
}

// known checks that a code exists, if its code system is in the packages. Another version of the
// code system may have other codes.
func (c *checker) known(p place, o Object) {
	url, _ := o["system"].(string)
	code, _ := o["code"].(string)
	version, _ := o["version"].(string)
	if url == "" || code == "" || !c.mayLookUp(p, url) {
		return
	}
	system, err := c.library.CodeSystem(url)
	if err != nil {
		c.err = err
	}
	if system != nil && system.complete {
		if version != "" && version != system.version {
			return
		}
		switch c.has(system, url, code) {
		case no:
			c.add(Broken, UnknownCode, p.path, "has a code that does not exist in "+short(url))
		case unknown:
			c.add(Unchecked, UnknownCode, p.path, "has a code that could not be checked, from "+short(url))
		}
		return
	}
	if c.terms == nil || c.err != nil {
		return
	}
	switch c.ask(Question{System: url, Code: code}) {
	case no:
		if version == "" {
			c.add(Broken, UnknownCode, p.path, "has a code that does not exist in "+short(url)+", says the terminology server")
			return
		}
		fallthrough // the terminology server may have another version
	case unknown:
		c.add(Unchecked, UnknownCode, p.path, "has a code that could not be checked, from "+short(url))
	}
}

// ask asks the terminology server, if there is one.
func (c *checker) ask(q Question) answer {
	if c.terms == nil || q.System == "" || q.Code == "" || isExpression(q.System, q.Code) {
		return unknown
	}
	return c.terms.Ask(q)
}

// isExpression reports whether it is made of several codes. SNOMED CT and ICD-11 allow that, and few
// servers understand it.
func isExpression(system, code string) bool {
	switch system {
	case "http://snomed.info/sct":
		return strings.Trim(code, "0123456789") != ""
	case "http://id.who.int/icd/release/11/mms":
		return strings.ContainsAny(code, "&/")
	}
	return false
}

const (
	maxStored   = 2000  // how many questions one resource can ask, one by one, about codes that are not in memory
	maxTogether = 20000 // how many of its codes are looked up together
)

// has reports whether a complete code system has a code.
func (c *checker) has(s *CodeSystem, url, code string) answer {
	if s.stored == nil {
		return is(s.has(code))
	}
	if !c.together[url] {
		c.together[url] = true
		c.lookUpTogether(s, url)
	}
	return c.askStored(url, code, "", func() (bool, error) {
		found, err := s.stored.Have([]string{code})
		return found[code], err
	})
}

// lookUpTogether asks once about all codes that the resource has from a code system. One question for
// each would take long, and the database transaction is open all that time.
func (c *checker) lookUpTogether(s *CodeSystem, url string) {
	codes := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case Object:
			if code, _ := v["code"].(string); code != "" && v["system"] == url && len(codes) < maxTogether && !isExpression(url, code) {
				codes[code] = true
			}
			for _, x := range v {
				walk(x)
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(c.whole)
	if len(codes) == 0 || c.err != nil {
		return
	}
	found, err := s.stored.Have(slices.Collect(maps.Keys(codes)))
	if err != nil {
		c.err = err
		return
	}
	for code := range codes {
		c.stored[Question{System: url, Code: code}] = is(found[code])
	}
}

// lets reports whether a filter lets a code of a complete code system through.
func (c *checker) lets(s *CodeSystem, url, code string, f codeFilter) answer {
	if s.stored == nil {
		return s.lets(code, f)
	}
	if f.property != "concept" && f.property != "code" {
		return unknown
	}
	under := func(code, parent string) answer {
		return c.askStored(url, code, parent, func() (bool, error) { return s.stored.Under(code, parent) })
	}
	same := code == f.value
	switch f.op {
	case "=":
		return is(same)
	case "is-a":
		if same {
			return yes
		}
		return under(code, f.value)
	case "descendent-of":
		return under(code, f.value)
	case "is-not-a":
		if same {
			return no
		}
		return yes - under(code, f.value) // the opposite
	}
	return unknown
}

// askStored asks each question once.
func (c *checker) askStored(url, code, parent string, find func() (bool, error)) answer {
	key := Question{System: url, Code: code, Parent: parent}
	if a, ok := c.stored[key]; ok {
		return a
	}
	if c.err != nil || c.asked >= maxStored || isExpression(url, code) {
		return unknown
	}
	c.asked++
	found, err := find()
	if err != nil {
		c.err = err
		return unknown
	}
	c.stored[key] = is(found)
	return is(found)
}

func is(ok bool) answer {
	if ok {
		return yes
	}
	return no
}

// mayLookUp limits how many addresses one resource can make the library look for.
func (c *checker) mayLookUp(p place, url string) bool {
	if !c.looked[url] && len(c.looked) >= maxLookUps {
		c.add(Unchecked, TooComplex, p.path, fmt.Sprintf("has extensions or code systems that were not checked, because the resource uses more than %d", maxLookUps))
		return false
	}
	c.looked[url] = true
	return true
}

func (c *checker) claims(p place, urls []string) {
	o, _ := p.Value.(Object)
	meta, _ := o["meta"].(Object)
	urls = slices.Concat(urls, texts(meta["profile"]))
	slices.Sort(urls)
	for _, url := range slices.Compact(urls) {
		if !IsCoreProfile(p.Type, url) {
			c.profile(p, url)
		}
	}
}

// profile checks a value against one profile.
func (c *checker) profile(p place, url string) {
	profile := c.find(url)
	if profile == nil {
		code := UnknownProfile
		if p.Type == "Extension" {
			code = UnknownExt
		}
		c.add(Unchecked, code, p.path, "was not checked against "+short(url)+", which is not in the packages in use")
		return
	}
	if profile.problem != "" {
		c.add(Unchecked, UnusableProfile, p.path, "was not checked against "+short(url)+": "+profile.problem)
		return
	}
	if !isA(p.Type, profile.Type) {
		c.add(Broken, WrongProfile, p.path, "must be a "+profile.Type+" to follow "+short(url))
		return
	}
	c.node(p, profile.root)
}

func (c *checker) find(url string) *Profile {
	if c.err != nil {
		return nil
	}
	p, err := c.library.Profile(url)
	if err != nil {
		c.err = err
	}
	return p
}

// node checks one value against an element of a profile, and then everything inside it.
func (c *checker) node(p place, n *profileNode) {
	if *c.steps--; *c.steps < 0 || c.err != nil {
		return
	}
	if c.depth++; c.depth > maxProfileDepth {
		c.add(Unchecked, TooComplex, p.path, "is nested too deeply to check against profiles")
		c.depth--
		return
	}
	defer func() { c.depth-- }()

	if n.fixed != nil && !sameValue(n.fixed, p.Value) {
		c.add(Broken, NotFixedValue, p.path, "must be exactly the value that the profile sets")
	}
	if n.pattern != nil && !hasPattern(n.pattern, p.Value) {
		c.add(Broken, NotFixedValue, p.path, "must have the value that the profile sets")
	}
	if s, ok := p.Value.(string); ok && n.length > 0 && utf8.RuneCountInString(s) > n.length {
		c.add(Broken, TooLong, p.path, fmt.Sprintf("must have at most %d characters", n.length))
	}
	for limit, wrong := range map[*any]int{&n.low: -1, &n.high: 1} {
		if *limit == nil || p.Value == nil {
			continue
		}
		if order, known := compare(p.Item, Item{Type: p.Type, Value: *limit}); !known {
			c.add(Unchecked, OutOfRange, p.path, "was not compared with the lowest or highest value in the profile")
		} else if order == wrong {
			c.add(Broken, OutOfRange, p.path, "is outside the range that the profile allows")
		}
	}
	if n.binding != nil {
		c.binding(p, n.binding)
	}
	c.types(p, n)
	for _, r := range n.rules {
		c.rule(p, r)
	}
	for _, child := range n.children {
		c.element(p, child)
	}
}

func (c *checker) rule(p place, r profileRule) {
	name := r.human + " (" + r.key + ")"
	add := func(level Level, message string) {
		c.report(Finding{level, Issue{Code: Rule, Path: p.path, Message: message, Rule: r.key}})
	}
	if r.problem != "" {
		add(Unchecked, "was not checked for this rule, because "+r.problem+": "+name)
		return
	}
	unsure := false
	member := func(it Item, valueSet string) []Item {
		best := no
		for _, code := range codings(it) {
			best = max(best, c.inValueSet(valueSet, code, nil))
		}
		if best == unknown {
			unsure = true
			return nil
		}
		return yesNo(best == yes)
	}
	found, err := r.expression.run(&context{root: c.scope, resource: c.current, steps: c.steps, member: member}, p.Item)
	if err != nil {
		c.add(Broken, TooComplex, p.path, err.Error())
		return
	}
	yes, known := truth(found)
	if unsure && !(known && yes) {
		add(Unchecked, "was not checked for this rule, because it needs a code list that is not in the packages in use: "+name)
	} else if !known {
		add(Unchecked, "could not be checked for this rule, because it needs a value that is missing or not exact enough: "+name)
	} else if !yes {
		level := Broken
		if r.warning {
			level = Advice
		}
		add(level, "breaks the rule: "+name)
	}
}

// element checks all values of one element: how many there are, each of them, and the slices.
func (c *checker) element(parent place, n *profileNode) {
	list := places(parent, n.name)
	c.count(parent, n, len(list))
	for _, p := range list {
		c.node(p, n)
	}
	if len(n.slices) == 0 {
		return
	}
	at := parent.path + "." + n.name
	if n.slicing == nil || len(n.slicing.discriminators) == 0 {
		c.add(Unchecked, Slices, at, "was not checked against the slices of the profile, because it does not say how to tell them apart")
		return
	}
	if n.slicing.ordered {
		c.add(Unchecked, Slices, at, "was not checked for the order of the slices")
	}
	counts := make([]int, len(n.slices))
	unsure := false
	for _, p := range list {
		chosen := -1
		for i, s := range n.slices {
			switch c.belongs(p, s, n.slicing.discriminators) {
			case yes:
				chosen = i
			case unknown:
				unsure = true
				c.add(Unchecked, Slices, p.path, "was not checked against the slice "+s.slice+", because it is not known whether it belongs to it")
			}
			if chosen >= 0 {
				break
			}
		}
		if chosen >= 0 {
			counts[chosen]++
			c.node(p, n.slices[chosen])
		} else if n.slicing.closed && !unsure {
			c.add(Broken, NotAllowed, p.path, "is not one of the kinds that the profile allows")
		}
	}
	for i, s := range n.slices {
		if !unsure {
			c.count(parent, s, counts[i])
		} else if s.max >= 0 && counts[i] > s.max {
			c.count(parent, s, counts[i])
		}
	}
}

func (c *checker) count(parent place, n *profileNode, found int) {
	at, what := parent.path+"."+n.name, ""
	if n.slice != "" {
		what = " of the kind " + n.slice
	}
	switch {
	case found < n.min && n.min == 1:
		c.add(Broken, Required, at, "is required by the profile"+what)
	case found < n.min:
		c.add(Broken, Required, at, fmt.Sprintf("must have at least %d values%s", n.min, what))
	case n.max == 0 && found > 0:
		c.add(Broken, NotAllowed, at, "is not allowed by the profile"+what)
	case n.max > 0 && found > n.max:
		c.add(Broken, TooMany, at, fmt.Sprintf("must have at most %d values%s", n.max, what))
	}
}

// types checks the type of a value, and the profiles that go with the type.
func (c *checker) types(p place, n *profileNode) {
	if len(n.types) == 0 || p.Type == "Element" {
		return
	}
	var allowed []profileType
	for _, t := range n.types {
		if t.code == p.Type || isA(p.Type, t.code) || strings.HasPrefix(t.code, "http://hl7.org/fhirpath/") || definitions[t.code] == nil && primitives[t.code] == nil {
			allowed = append(allowed, t)
		}
	}
	if len(allowed) == 0 {
		c.add(Broken, WrongType, p.path, "must have one of the types that the profile allows")
		return
	}
	var profiles, targets []string
	for _, t := range allowed {
		if len(t.profiles) == 0 {
			profiles = nil
			break
		}
		profiles = append(profiles, t.profiles...)
	}
	for _, t := range allowed {
		targets = append(targets, t.targets...)
	}
	if !slices.ContainsFunc(profiles, func(url string) bool { return IsCoreProfile(p.Type, url) || isQuantity(url) }) {
		c.oneOf(p, profiles)
	}
	c.target(p, targets)
}

// isQuantity reports whether url is one of the two narrower quantities that are types of their own here.
func isQuantity(url string) bool {
	return url == CoreProfiles+"SimpleQuantity" || url == CoreProfiles+"MoneyQuantity"
}

// oneOf checks that a value follows at least one of the profiles.
func (c *checker) oneOf(p place, urls []string) {
	if len(urls) == 1 {
		c.profile(p, urls[0])
		return
	}
	unsure := false
	for _, url := range urls {
		switch c.follows(p, url) {
		case yes:
			return
		case unknown:
			unsure = true
		}
	}
	if unsure {
		c.add(Unchecked, NoProfileFits, p.path, "was not checked completely against the profiles for its type")
	} else if len(urls) > 0 {
		c.add(Broken, NoProfileFits, p.path, "must follow one of these profiles: "+shortList(urls))
	}
}

// target checks what a reference points to, as far as that is known without reading other records.
func (c *checker) target(p place, urls []string) {
	if len(urls) == 0 {
		return
	}
	to, whole := c.resolve(p.Item)
	if to.Type == "" {
		return
	}
	unsure := false
	for _, url := range urls {
		core, isCore := strings.CutPrefix(url, CoreProfiles)
		if isCore && definitions[core] != nil {
			if isA(to.Type, core) {
				return
			}
			continue
		}
		profile := c.find(url)
		if profile == nil {
			unsure = true
			c.add(Unchecked, UnknownProfile, p.path, "was not checked against "+short(url)+", which is not in the packages in use")
		} else if isA(to.Type, profile.Type) {
			if !whole {
				return // the other record is not looked at
			}
			switch c.follows(place{to, p.path}, url) {
			case yes:
				return
			case unknown:
				unsure = true
			}
		}
	}
	if !unsure {
		c.add(Broken, WrongTarget, p.path, "must refer to one of: "+shortList(urls))
	}
}

// resolve finds what a reference points to. whole is false when only its type is known.
func (c *checker) resolve(it Item) (found Item, whole bool) {
	s, ok := it.Value.(string)
	if o, isObject := it.Value.(Object); isObject {
		s, ok = o["reference"].(string)
	}
	if ok && s != "" && s[0] != '#' {
		if o := c.entries[s]; o != nil {
			return item("Resource", o, nil), true
		}
		if parts := strings.Split(c.base, "/"); len(parts) > 2 {
			if o := c.entries[strings.Join(parts[:len(parts)-2], "/")+"/"+s]; o != nil {
				return item("Resource", o, nil), true
			}
		}
	}
	found, ok = resolve(&context{root: c.scope}, it)
	return found, ok && strings.HasPrefix(s, "#")
}

// ---- Slices ----

// An answer can be unknown, for example when a code list is not in any package.
type answer int

const (
	no answer = iota
	unknown
	yes
)

// quietly runs a check without reporting what it finds.
func (c *checker) quietly(check func()) answer {
	if c.depth > maxProfileDepth/2 {
		return unknown
	}
	outerFindings, outerSeen := c.findings, c.seen
	c.findings, c.seen = &[]Finding{}, map[string]bool{}
	check()
	result := yes
	for _, f := range *c.findings {
		if f.Level == Broken {
			result = no
			break
		} else if f.Level == Unchecked {
			result = unknown
		}
	}
	c.findings, c.seen = outerFindings, outerSeen
	return result
}

func (c *checker) follows(p place, url string) answer {
	o, _ := p.Value.(Object)
	if _, isResource := o["resourceType"]; isResource && p.Type != c.current.Type {
		outer := *c
		c.current = p.Item
		defer func() { c.current = outer.current }()
	}
	return c.quietly(func() { c.profile(p, url) })
}

// belongs reports whether a value belongs to a slice.
func (c *checker) belongs(p place, slice *profileNode, discriminators []discriminator) answer {
	result := yes
	for _, d := range discriminators {
		result = min(result, c.matches(p, slice, d))
		if result == no {
			return no
		}
	}
	return result
}

func (c *checker) matches(p place, slice *profileNode, d discriminator) answer {
	// Extensions are the most common slices, and the address of the profile is their url.
	if p.Type == "Extension" && d.path == "url" && len(slice.types) == 1 && len(slice.types[0].profiles) == 1 {
		o, _ := p.Value.(Object)
		url, _, _ := strings.Cut(slice.types[0].profiles[0], "|")
		if o["url"] == url {
			return yes
		}
		return no
	}
	steps, ok := splitPath(d.path)
	if !ok {
		return unknown
	}
	nodes, values, known := []*profileNode{slice}, []place{p}, true
	for _, step := range steps {
		if nodes, values, known = c.follow(nodes, values, step); !known {
			return unknown
		}
	}
	if d.kind == "exists" {
		wanted := slices.ContainsFunc(nodes, func(n *profileNode) bool { return n.min > 0 })
		refused := slices.ContainsFunc(nodes, func(n *profileNode) bool { return n.max == 0 })
		switch {
		case wanted == refused:
			return unknown
		case wanted == (len(values) > 0):
			return yes
		}
		return no
	}
	if len(values) == 0 {
		return no
	}
	best := no
	for _, v := range values {
		best = max(best, c.fits(v, nodes, d.kind))
	}
	return best
}

// fits reports whether a value is what a discriminator asks for.
func (c *checker) fits(p place, nodes []*profileNode, kind string) answer {
	result, asked := yes, false
	for _, n := range nodes {
		switch kind {
		case "value", "pattern":
			if !n.sets() {
				continue
			}
			asked = true
			result = min(result, c.quietly(func() { c.values(p, n) }))
		case "type":
			if len(n.types) == 0 {
				continue
			}
			asked = true
			if !slices.ContainsFunc(n.types, func(t profileType) bool { return isA(p.Type, t.code) }) {
				return no
			}
		case "profile":
			var urls []string
			for _, t := range n.types {
				urls = append(append(urls, t.profiles...), t.targets...)
			}
			if len(urls) == 0 {
				continue
			}
			asked = true
			best := no
			for _, url := range urls {
				if o, _ := p.Value.(Object); len(o) == 0 { // only its type is known
					if profile := c.find(url); profile == nil || isA(p.Type, profile.Type) {
						best = max(best, unknown)
					}
				} else if IsCoreProfile(p.Type, url) {
					best = yes
				} else {
					best = max(best, c.follows(p, url))
				}
			}
			result = min(result, best)
		}
	}
	if !asked {
		return unknown
	}
	return result
}

// sets reports whether an element or something inside it has a value that can tell slices apart.
func (n *profileNode) sets() bool {
	return n.fixed != nil || n.pattern != nil || n.binding != nil && n.binding.strength == "required" ||
		slices.ContainsFunc(n.children, (*profileNode).sets) || slices.ContainsFunc(n.slices, (*profileNode).sets)
}

// values checks only what tells slices apart: set values and required code lists.
func (c *checker) values(p place, n *profileNode) {
	if n.fixed != nil && !sameValue(n.fixed, p.Value) || n.pattern != nil && !hasPattern(n.pattern, p.Value) {
		c.add(Broken, NotFixedValue, p.path, "")
		return
	}
	if n.binding != nil && n.binding.strength == "required" {
		c.binding(p, n.binding)
	}
	for _, child := range n.children {
		if !child.sets() {
			continue
		}
		list := places(p, child.name)
		if len(list) < child.min {
			c.add(Broken, NotFixedValue, p.path, "")
		}
		for _, v := range list {
			c.values(v, child)
		}
		for _, s := range child.slices {
			if s.min > 0 && s.sets() && !slices.ContainsFunc(list, func(v place) bool {
				return c.quietly(func() { c.values(v, s) }) != no
			}) {
				c.add(Broken, NotFixedValue, p.path, "")
			}
		}
	}
}

// splitPath reads the small part of FHIRPath that discriminators may use.
func splitPath(path string) (steps []string, ok bool) {
	for path != "" {
		end, inside := len(path), 0
		for i, r := range path {
			if r == '(' {
				inside++
			} else if r == ')' {
				inside--
			} else if r == '.' && inside == 0 {
				end = i
				break
			}
		}
		if step := path[:end]; step != "$this" {
			steps = append(steps, step)
		}
		path = strings.TrimPrefix(path[end:], ".")
	}
	return steps, len(steps) < 10
}

// follow takes one step of a discriminator, in the profile and in the resource.
func (c *checker) follow(nodes []*profileNode, values []place, step string) (_ []*profileNode, found []place, known bool) {
	if step == "resolve()" {
		for _, v := range values {
			to, _ := c.resolve(v.Item)
			if to.Type == "" {
				return nil, nil, false
			}
			found = append(found, place{to, v.path})
		}
		// What the reference may point to is what the resolved resource must follow.
		var next []*profileNode
		for _, n := range nodes {
			target := &profileNode{max: -1}
			for _, t := range n.types {
				for _, url := range t.targets {
					if core, ok := strings.CutPrefix(url, CoreProfiles); ok && definitions[core] != nil {
						target.types = append(target.types, profileType{code: core, profiles: []string{url}})
					} else if p := c.find(url); p != nil {
						target.types = append(target.types, profileType{code: p.Type, profiles: []string{url}})
					} else {
						return nil, nil, false
					}
				}
			}
			next = append(next, target)
		}
		return next, found, true
	}
	name, argument, isCall := strings.Cut(step, "(")
	argument = strings.Trim(argument, "')")
	if isCall && name != "extension" && name != "ofType" {
		return nil, nil, false
	}
	if name == "ofType" {
		return nodes, slices.DeleteFunc(slices.Clone(values), func(v place) bool { return !isA(v.Type, argument) }), true
	}
	for _, v := range values {
		for _, p := range places(v, name) {
			if o, _ := p.Value.(Object); isCall && o["url"] != argument {
				continue
			}
			found = append(found, p)
		}
	}
	var next []*profileNode
	for _, n := range nodes {
		children := n.children
		if len(children) == 0 { // the profile of the type says more
			for _, t := range n.types {
				for _, url := range t.profiles {
					if p := c.find(url); p != nil && p.root != nil {
						children = append(children, p.root.children...)
					}
				}
			}
		}
		for _, child := range children {
			if strings.TrimSuffix(child.name, "[x]") != name {
				continue
			}
			if !isCall {
				next = append(next, child)
				continue
			}
			for _, s := range child.slices {
				if len(s.types) == 1 && slices.Contains(s.types[0].profiles, argument) {
					next = append(next, s)
				}
			}
		}
	}
	return next, found, true
}

// places returns the values of an element, with their paths.
func places(p place, name string) (found []place) {
	o, ok := p.Value.(Object)
	typ := p.Type
	if !ok {
		if o, ok = p.extra.(Object); !ok {
			return nil
		}
		typ = "Element"
	}
	d := definitions[typ]
	if d == nil {
		return nil
	}
	names := []string{name}
	if choice, ok := strings.CutSuffix(name, "[x]"); ok {
		names = d.choices[choice]
	} else if d.choices[name] != nil {
		names = d.choices[name]
	}
	for _, name := range names {
		e := d.elements[name]
		if e == nil {
			continue
		}
		for i, it := range values(o, name, e) {
			at := p.path + "." + name
			if e.repeats {
				at = fmt.Sprintf("%s[%d]", at, i)
			}
			found = append(found, place{it, at})
		}
	}
	return found
}

// ---- Values and codes ----

// sameValue reports whether two values are the same. 1.0 and 1.00 are not, as FHIR wants it.
func sameValue(want, got any) bool {
	switch want := want.(type) {
	case Object:
		got, ok := got.(Object)
		if !ok || len(got) != len(want) {
			return false
		}
		for name, value := range want {
			if !sameValue(value, got[name]) {
				return false
			}
		}
		return true
	case []any:
		got, ok := got.([]any)
		return ok && slices.EqualFunc(want, got, sameValue)
	}
	switch got.(type) {
	case Object, []any:
		return false
	}
	return want == got
}

// hasPattern reports whether a value has at least everything in the pattern.
func hasPattern(want, got any) bool {
	switch want := want.(type) {
	case Object:
		got, ok := got.(Object)
		if !ok {
			return false
		}
		for name, value := range want {
			if !hasPattern(value, got[name]) {
				return false
			}
		}
		return true
	case []any:
		got, ok := got.([]any)
		return ok && !slices.ContainsFunc(want, func(w any) bool {
			return !slices.ContainsFunc(got, func(g any) bool { return hasPattern(w, g) })
		})
	}
	return sameValue(want, got)
}

// coding is one code, and the code system it is from.
type coding struct {
	system, code string
	plain        bool // an element that is only a code, so nobody wrote the system
}

func codings(it Item) (list []coding) {
	one := func(o Object) {
		system, _ := o["system"].(string)
		code, _ := o["code"].(string)
		if code != "" {
			list = append(list, coding{system: system, code: code})
		}
	}
	switch v := it.Value.(type) {
	case string:
		return []coding{{code: v, plain: true}}
	case Object:
		if it.Type != "CodeableConcept" {
			one(v)
			return list
		}
		for _, o := range objects(v["coding"]) {
			one(o)
		}
	}
	return list
}

func (c *checker) binding(p place, b *binding) {
	list := codings(p.Item)
	if p.Value == nil {
		return // only an extension, such as one that says why the code is missing
	}
	level, message := Broken, "must have a code from the value set "+short(b.valueSet)
	if b.strength == "extensible" {
		if len(list) == 0 {
			return // text is allowed when no code fits
		}
		level, message = Advice, "should have a code from the value set "+short(b.valueSet)+", unless none of them fits"
	}
	best := no
	for _, code := range list {
		best = max(best, c.inValueSet(b.valueSet, code, nil))
	}
	switch best {
	case no:
		c.add(level, NotInValueSet, p.path, message)
	case unknown:
		c.add(Unchecked, NotInValueSet, p.path, "has a code that could not be checked against the value set "+short(b.valueSet))
	}
}

// inValueSet reports whether a code is in a value set. open lists the value sets being looked at, so
// that two that contain each other come to an end.
func (c *checker) inValueSet(url string, code coding, open []string) answer {
	url, _, _ = strings.Cut(url, "|")
	if slices.Contains(open, url) || len(open) > 10 || c.err != nil {
		return unknown
	}
	if *c.steps--; *c.steps < 0 {
		return unknown
	}
	set, err := c.library.ValueSet(url)
	if err != nil {
		c.err = err
		return unknown
	}
	if set == nil {
		if name, ok := strings.CutPrefix(url, coreValueSets); ok && coreSets[name] != nil {
			core := coreSets[name]
			if core.has(code.system, code.code) || code.plain && core.any[code.code] {
				return yes
			}
			return no
		}
		return c.ask(Question{System: code.system, Code: code.code, ValueSet: url})
	}
	open = append(slices.Clone(open), url)
	if set.expansion != nil {
		if set.expansion[code] || code.plain && set.plain[code.code] {
			return yes
		}
		return no
	}
	result := no
	for _, part := range set.include {
		result = max(result, c.inPart(part, code, open))
	}
	for _, part := range set.exclude {
		if result == no {
			break
		}
		switch c.inPart(part, code, open) {
		case yes:
			result = no
		case unknown:
			result = unknown
		}
	}
	if result == unknown {
		return c.ask(Question{System: code.system, Code: code.code, ValueSet: url})
	}
	return result
}

func (c *checker) inPart(part valueSetPart, code coding, open []string) answer {
	result := yes
	for _, url := range part.sets {
		result = min(result, c.inValueSet(url, code, open))
	}
	if part.system == "" || result == no {
		return result
	}
	if !code.plain && code.system != part.system {
		return no
	}
	if part.codes != nil {
		if part.codes[code.code] {
			return result
		}
		return no
	}
	system, err := c.library.CodeSystem(part.system)
	if err != nil {
		c.err = err
	}
	if system == nil || !system.complete {
		return min(result, c.askPart(part, code))
	}
	if result = min(result, c.has(system, part.system, code.code)); result == no {
		return no
	}
	for _, f := range part.filters {
		if result = min(result, c.lets(system, part.system, code.code, f)); result == no {
			return no
		}
	}
	return result
}

// askPart asks about a code whose code system is not in the packages.
func (c *checker) askPart(part valueSetPart, code coding) answer {
	if code.plain {
		return unknown
	}
	result := c.ask(Question{System: part.system, Code: code.code})
	for _, f := range part.filters {
		switch {
		case result == no:
			return no
		case f.property != "concept" || f.op != "is-a" && f.op != "descendent-of":
			result = unknown
		case f.value == code.code:
			if f.op == "descendent-of" {
				return no
			}
		default:
			result = min(result, c.ask(Question{System: part.system, Code: code.code, Parent: f.value}))
		}
	}
	return result
}

// ValueSet is a list of codes from a FHIR package.
type ValueSet struct {
	include, exclude []valueSetPart
	expansion        map[coding]bool // only when there is no other way to know
	plain            map[string]bool
}

type valueSetPart struct {
	system  string
	codes   map[string]bool // nil means all codes that the filters let through
	sets    []string        // the code must be in all of these too
	filters []codeFilter
}

type codeFilter struct{ property, op, value string }

// ReadValueSet reads a ValueSet.
func ReadValueSet(content []byte) (*ValueSet, error) {
	o, err := Parse(content)
	if err != nil {
		return nil, err
	}
	set := &ValueSet{}
	compose, _ := o["compose"].(Object)
	parts := func(v any) (list []valueSetPart) {
		for _, p := range objects(v) {
			part := valueSetPart{sets: texts(p["valueSet"])}
			part.system, _ = p["system"].(string)
			for _, c := range objects(p["concept"]) {
				if part.codes == nil {
					part.codes = map[string]bool{}
				}
				code, _ := c["code"].(string)
				part.codes[code] = true
			}
			for _, f := range objects(p["filter"]) {
				property, _ := f["property"].(string)
				op, _ := f["op"].(string)
				value, _ := f["value"].(string)
				part.filters = append(part.filters, codeFilter{property, op, value})
			}
			list = append(list, part)
		}
		return list
	}
	set.include, set.exclude = parts(compose["include"]), parts(compose["exclude"])
	expansion, _ := o["expansion"].(Object)
	codes := objects(expansion["contains"])
	if len(set.include) == 0 && len(codes) > 0 {
		set.expansion, set.plain = map[coding]bool{}, map[string]bool{}
		var add func(list []Object)
		add = func(list []Object) {
			for _, c := range list {
				system, _ := c["system"].(string)
				code, _ := c["code"].(string)
				if code != "" && c["abstract"] != true {
					set.expansion[coding{system: system, code: code}] = true
					set.plain[code] = true
				}
				add(objects(c["contains"]))
			}
		}
		add(codes)
	}
	return set, nil
}

// CodeSystem is a list of codes and their meaning, from a FHIR package.
type CodeSystem struct {
	version  string
	complete bool
	anyCase  bool
	parents  map[string][]string // of every code
	// The values of each property, by code. A property that no code has is only in here if the code
	// system defines it. Without that, a filter by it can't be decided.
	properties map[string]map[string][]string
	stored     Codes // instead of parents and properties, if not nil
}

// Codes are the codes of a code system that is too large to be in memory.
type Codes interface {
	Have(codes []string) (map[string]bool, error) // those that exist
	Under(code, parent string) (bool, error)      // whether code is a narrower meaning of parent
}

// With returns the code system with codes that are looked up when they are needed.
func (s *CodeSystem) With(codes Codes) *CodeSystem {
	return &CodeSystem{version: s.version, complete: s.complete, stored: codes}
}

// ReadCodeSystem reads a CodeSystem.
func ReadCodeSystem(content []byte) (*CodeSystem, error) {
	o, err := Parse(content)
	if err != nil {
		return nil, err
	}
	s := &CodeSystem{complete: o["content"] == "complete", anyCase: o["caseSensitive"] == false, parents: map[string][]string{}, properties: map[string]map[string][]string{"display": {}}}
	for _, p := range objects(o["property"]) {
		if name, _ := p["code"].(string); name != "" {
			s.properties[name] = map[string][]string{}
		}
	}
	s.version, _ = o["version"].(string)
	var add func(list []Object, parent string)
	add = func(list []Object, parent string) {
		for _, c := range list {
			code, _ := c["code"].(string)
			code = s.key(code)
			if s.parents[code] == nil {
				s.parents[code] = []string{}
			}
			if parent != "" {
				s.parents[code] = append(s.parents[code], parent)
			}
			if display, ok := c["display"].(string); ok {
				s.properties["display"][code] = []string{display}
			}
			for _, p := range objects(c["property"]) {
				s.addProperty(code, p)
				if up, ok := p["valueCode"].(string); ok && (p["code"] == "subsumedBy" || p["code"] == "parent") {
					s.parents[code] = append(s.parents[code], s.key(up))
				}
			}
			add(objects(c["concept"]), code)
		}
	}
	add(objects(o["concept"]), "")
	return s, nil
}

func (s *CodeSystem) addProperty(code string, p Object) {
	name, _ := p["code"].(string)
	for key, value := range p {
		if !strings.HasPrefix(key, "value") {
			continue
		}
		if coding, ok := value.(Object); ok {
			value = coding["code"]
		}
		switch value := value.(type) {
		case string, bool, json.Number:
			if s.properties[name] == nil {
				s.properties[name] = map[string][]string{}
			}
			s.properties[name][code] = append(s.properties[name][code], fmt.Sprint(value))
		}
	}
}

// lets reports whether a filter of a value set lets a code through.
// See https://hl7.org/fhir/R4/valueset-filter-operator.html
func (s *CodeSystem) lets(code string, f codeFilter) answer {
	same := s.key(code) == s.key(f.value)
	switch f.op {
	case "is-a", "descendent-of", "is-not-a", "generalizes":
		if f.property != "concept" && f.property != "code" {
			return unknown
		}
		switch f.op {
		case "is-a":
			return is(same || s.isUnder(code, f.value))
		case "descendent-of":
			return is(s.isUnder(code, f.value))
		case "is-not-a":
			return is(!same && !s.isUnder(code, f.value))
		}
		return is(same || s.isUnder(f.value, code))
	}

	var values []string
	switch f.property {
	case "concept", "code":
		values, f.value = []string{s.key(code)}, s.key(f.value)
	case "parent":
		values, f.value = s.parents[s.key(code)], s.key(f.value)
	default:
		all, defined := s.properties[f.property]
		if !defined {
			return unknown
		}
		values = all[s.key(code)]
	}
	switch f.op {
	case "=":
		if len(values) == 0 && f.value == "false" {
			return unknown // it may be false when nothing is written
		}
		return is(slices.Contains(values, f.value))
	case "in", "not-in":
		found := slices.ContainsFunc(strings.Split(f.value, ","), func(one string) bool { return slices.Contains(values, strings.TrimSpace(one)) })
		return is(found == (f.op == "in"))
	case "exists":
		if f.value != "true" && f.value != "false" {
			return unknown
		}
		return is((len(values) > 0) == (f.value == "true"))
	case "regex":
		pattern, err := regexp.Compile("^(?:" + f.value + ")$")
		if err != nil {
			return unknown
		}
		return is(slices.ContainsFunc(values, pattern.MatchString))
	}
	return unknown
}

func (s *CodeSystem) key(code string) string {
	if s.anyCase {
		return strings.ToLower(code)
	}
	return code
}

func (s *CodeSystem) has(code string) bool { return s.parents[s.key(code)] != nil }

// isUnder reports whether code is a narrower meaning of parent.
func (s *CodeSystem) isUnder(code, parent string) bool {
	parent = s.key(parent)
	seen := map[string]bool{}
	next := []string{s.key(code)}
	for len(next) > 0 {
		at := next[0]
		next = next[1:]
		for _, up := range s.parents[at] {
			if up == parent {
				return true
			}
			if !seen[up] {
				seen[up] = true
				next = append(next, up)
			}
		}
	}
	return false
}

// short keeps an address from filling the answer. It can come from the caller.
func short(url string) string { return printable(url) }

func shortList(urls []string) string {
	names := []string{}
	for _, url := range urls[:min(len(urls), 8)] {
		names = append(names, short(url))
	}
	return strings.Join(names, ", ")
}
