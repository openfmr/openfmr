// Command generate turns the official FHIR R4 definitions into definitions.txt, and the
// official search parameters into ../search/parameters.txt.
//
// Download https://hl7.org/fhir/R4/definitions.json.zip, then run in internal/fhir:
//
//	go run ./generate path/to/definitions.json.zip
//
// The result is committed, so building OpenFMR needs no download.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// The one release this was made for. FHIR publishes corrections as new releases.
const wantSum = "ecd74b1d57d86869992b4171e490d1a3fcebb8877110756b73f7be0f7159f534"

type resource struct {
	ResourceType, URL, Name, Kind, Derivation, BaseDefinition, Content string

	Snapshot struct{ Element []element }
	Compose  struct{ Include, Exclude []include }
	Concept  []concept

	// For search parameters and compartments.
	Code       string
	Base       []string
	Type       string
	Expression string
	Target     []string
	XpathUsage string
	Component  []struct{ Definition string }
	Resource   []struct {
		Code  string
		Param []string
	}
}

type element struct {
	Path, Max, ContentReference string
	Min                         int
	Base                        struct{ Path string }
	Type                        []struct {
		Code                   string
		Profile, TargetProfile []string
		Extension              []struct{ URL, ValueURL string }
	}
	Binding *struct{ Strength, ValueSet string }

	Constraint []struct{ Key, Severity, Human, Expression, Source string }
}

type include struct {
	System   string
	Concept  []concept
	Filter   []any
	ValueSet []string
}

type concept struct {
	Code    string
	Concept []concept
}

func main() {
	if len(os.Args) != 2 {
		fail("usage: go run ./generate path/to/definitions.json.zip")
	}
	data, err := os.ReadFile(os.Args[1])
	check(err)
	if sum := fmt.Sprintf("%x", sha256.Sum256(data)); sum != wantSum {
		fail("this is not the expected FHIR 4.0.1 file; its checksum is " + sum)
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	check(err)

	g := &generator{sets: map[string]resource{}, systems: map[string]resource{}, used: map[string]string{}}
	for _, name := range []string{"valuesets.json", "v3-codesystems.json", "v2-tables.json"} {
		for _, r := range read(z, name) {
			switch r.ResourceType {
			case "ValueSet":
				g.sets[r.URL] = r
			case "CodeSystem":
				g.systems[r.URL] = r
			}
		}
	}
	g.line("# Made by internal/fhir/generate from the official FHIR R4 (4.0.1) definitions. Do not edit.")
	g.line("# FHIR is published by HL7 under Creative Commons CC0. The format is explained in definitions.go.")
	for _, r := range slices.Concat(read(z, "profiles-types.json"), read(z, "profiles-resources.json")) {
		if r.ResourceType == "StructureDefinition" && (r.Kind == "resource" || r.Kind == "complex-type") {
			g.structure(r)
		}
	}
	g.valueSets()
	check(os.WriteFile("definitions.txt", g.out.Bytes(), 0o644))

	g.out.Reset()
	g.line("# Made by internal/fhir/generate from the official FHIR R4 (4.0.1) search parameters. Do not edit.")
	g.line("# FHIR is published by HL7 under Creative Commons CC0. The format is explained in param.go.")
	g.searchParameters(read(z, "search-parameters.json"))
	for _, r := range read(z, "profiles-resources.json") {
		if r.ResourceType != "CompartmentDefinition" || r.Code != "Patient" {
			continue
		}
		for _, c := range r.Resource {
			if len(c.Param) > 0 {
				g.line("@patient", c.Code, strings.Join(c.Param, "|"))
			}
		}
	}
	check(os.WriteFile("../search/parameters.txt", g.out.Bytes(), 0o644))
}

// searchParameters writes one line for each resource type and parameter.
func (g *generator) searchParameters(list []resource) {
	var lines []string
	codes := map[string]string{}
	for _, r := range list {
		codes[r.URL] = r.Code
	}
	for _, r := range list {
		switch {
		case r.Expression == "" || r.Type == "special" || r.XpathUsage != "normal":
			continue // not supported
		case slices.Contains(r.Base, "Resource") || slices.Contains(r.Base, "DomainResource"):
			continue // the same for every type, so written by hand in param.go
		}
		for _, base := range r.Base {
			// The expression covers every type the parameter is for.
			var parts []string
			for _, part := range split(r.Expression) {
				if part == base || strings.HasPrefix(strings.TrimLeft(part, "("), base+".") {
					parts = append(parts, part)
				}
			}
			if len(parts) == 0 && len(r.Base) == 1 {
				parts = split(r.Expression) // a few leave the type out
			}
			if len(parts) == 0 {
				fail("no expression for " + base + "." + r.Code)
			}
			targets := strings.Join(r.Target, "|")
			if r.Type == "composite" { // the parameters it is made of
				var names []string
				for _, c := range r.Component {
					names = append(names, codes[c.Definition])
				}
				targets = strings.Join(names, "|")
			}
			lines = append(lines, strings.Join([]string{base, r.Code, r.Type, strings.Join(parts, " | "), targets}, "\t"))
		}
	}
	slices.Sort(lines)
	for _, line := range lines {
		g.line(line)
	}
}

// split divides an expression at each | that is not in brackets.
func split(s string) (parts []string) {
	depth, start := 0, 0
	for i, r := range s {
		switch {
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r == '|' && depth == 0:
			parts = append(parts, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	return append(parts, strings.TrimSpace(s[start:]))
}

type generator struct {
	out           bytes.Buffer
	sets, systems map[string]resource
	used          map[string]string // name of each required value set, and its URL
}

func (g *generator) line(fields ...string) {
	g.out.WriteString(strings.Join(fields, "\t") + "\n")
}

func last(url string) string {
	url, _, _ = strings.Cut(url, "|")
	return url[strings.LastIndexByte(url, '/')+1:]
}

func (g *generator) structure(r resource) {
	list := r.Snapshot.Element
	for i, e := range list {
		// An element with children of its own is written as a separate type, named by its path.
		if i > 0 && (i+1 == len(list) || !strings.HasPrefix(list[i+1].Path, e.Path+".")) {
			continue
		}
		base := last(r.BaseDefinition)
		if i > 0 {
			base = e.Type[0].Code
		}
		g.line("@type", e.typeName(r), base)
		g.rules(r, e, "")
		if r.Derivation == "constraint" {
			continue // such as SimpleQuantity: the same elements with one more rule
		}
		for j, child := range list {
			name, ok := strings.CutPrefix(child.Path, e.Path+".")
			if !ok || strings.Contains(name, ".") || child.Base.Path != child.Path {
				continue // not a child, or inherited
			}
			hasChildren := j+1 < len(list) && strings.HasPrefix(list[j+1].Path, child.Path+".")
			g.element(name, child, hasChildren)
			if !hasChildren {
				g.rules(r, child, name)
			}
		}
	}
}

// typeName is the name of the type that starts at e.
func (e element) typeName(r resource) string {
	if r.Derivation == "constraint" {
		return last(r.URL)
	}
	return e.Path
}

func (g *generator) element(name string, e element, hasChildren bool) {
	var types, targets []string
	for _, t := range e.Type {
		code := t.Code
		for _, x := range t.Extension { // how the simple types are really named
			if strings.HasSuffix(x.URL, "/structuredefinition-fhir-type") {
				code = x.ValueURL
			}
		}
		if len(t.Profile) == 1 && code == "Quantity" {
			code = last(t.Profile[0])
		}
		types = append(types, code)
		for _, p := range t.TargetProfile {
			if t.Code == "Reference" && !slices.Contains(targets, last(p)) {
				targets = append(targets, last(p))
			}
		}
	}
	switch {
	case e.Path == "Resource.id":
		types = []string{"id"} // the definition says string, but the text of FHIR says id
	case hasChildren:
		types = []string{e.Path}
	case e.ContentReference != "":
		types = []string{e.ContentReference[1:]}
	}
	card := ""
	if e.Min > 0 {
		card += "!"
	}
	if e.Max == "*" {
		card += "*"
	}
	values := ""
	if b := e.Binding; b != nil && b.Strength == "required" && b.ValueSet != "" {
		url, _, _ := strings.Cut(b.ValueSet, "|")
		values = last(url)
		if old := g.used[values]; old != "" && old != url {
			fail("two value sets are named " + values)
		}
		g.used[values] = url
	}
	if slices.Contains(targets, "Resource") {
		targets = nil
	}
	g.line(name, strings.Join(types, "|"), card, values, strings.Join(targets, "|"))
}

// rules writes the constraints that must hold. Those that are only advice are left out.
func (g *generator) rules(r resource, e element, name string) {
	for _, c := range e.Constraint {
		if c.Severity == "error" && c.Key != "ele-1" && (c.Source == "" || c.Source == r.URL) {
			g.line("@rule", c.Key, name, c.Expression, strings.Join(strings.Fields(c.Human), " "))
		}
	}
}

func (g *generator) valueSets() {
	names := make([]string, 0, len(g.used))
	for name := range g.used {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		codes, ok := g.expand(g.used[name])
		if !ok {
			g.line("@values", name, "unchecked") // the codes are not part of FHIR
			continue
		}
		g.line("@values", name)
		for _, c := range codes {
			g.line(c...)
		}
	}
}

// expand returns lines with a code system and its codes.
func (g *generator) expand(url string) (lines [][]string, ok bool) {
	set, ok := g.sets[url]
	if !ok || len(set.Compose.Exclude) > 0 {
		return nil, false
	}
	for _, in := range set.Compose.Include {
		if len(in.Filter) > 0 || len(in.ValueSet) > 0 {
			return nil, false
		}
		concepts := in.Concept
		if len(concepts) == 0 {
			system, ok := g.systems[in.System]
			if !ok || system.Content != "complete" {
				return nil, false
			}
			concepts = system.Concept
		}
		line := []string{in.System}
		var add func([]concept)
		add = func(list []concept) {
			for _, c := range list {
				line = append(line, c.Code)
				add(c.Concept)
			}
		}
		add(concepts)
		lines = append(lines, line)
	}
	return lines, true
}

func read(z *zip.Reader, name string) (list []resource) {
	f, err := z.Open(name)
	check(err)
	defer f.Close()
	b, err := io.ReadAll(f)
	check(err)
	var bundle struct {
		Entry []struct{ Resource json.RawMessage }
	}
	check(json.Unmarshal(bytes.TrimPrefix(b, []byte("\uFEFF")), &bundle))
	for _, e := range bundle.Entry {
		var kind struct{ ResourceType string }
		check(json.Unmarshal(e.Resource, &kind))
		if !slices.Contains([]string{"StructureDefinition", "ValueSet", "CodeSystem", "SearchParameter", "CompartmentDefinition"}, kind.ResourceType) {
			continue
		}
		var r resource
		check(json.Unmarshal(e.Resource, &r))
		list = append(list, r)
	}
	return list
}

func check(err error) {
	if err != nil {
		fail(err.Error())
	}
}

func fail(message string) {
	fmt.Fprintln(os.Stderr, message)
	os.Exit(1)
}
