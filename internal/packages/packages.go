// Package packages reads FHIR packages: the .tgz files in which countries and organisations
// publish their profiles, extensions and code lists.
// See https://confluence.hl7.org/display/FHIR/NPM+Package+Specification
package packages

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A package can come from anywhere, so a small file must not be able to fill the memory or run forever.
var ( // changed only by tests
	maxFile     int64 = 64 << 20 // one file inside the package
	maxUnpacked int64 = 2 << 30  // everything in it; the largest known one has about 250 MB
)

// core is the package with FHIR R4 itself, which is built into OpenFMR.
const core = "hl7.fhir.r4.core"

// ID names one version of a package.
type ID struct{ Name, Version string }

func (id ID) String() string { return id.Name + "@" + id.Version }

var (
	namePattern    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
	versionPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.+_-]{0,63}$`)
)

func (id ID) valid() bool {
	return namePattern.MatchString(id.Name) && versionPattern.MatchString(id.Version)
}

// ParseID reads "name@version", or "name#version" as FHIR tools write it.
func ParseID(s string) (ID, error) {
	var id ID
	if i := strings.IndexAny(s, "@#"); i >= 0 {
		id = ID{s[:i], s[i+1:]}
	}
	if !id.valid() {
		return ID{}, fmt.Errorf("%q must be a package name and version, such as hl7.fhir.uv.ips@1.1.0", s)
	}
	return id, nil
}

// File is a package on this computer.
type File struct {
	ID
	Title        string
	FHIRVersion  string
	Dependencies []ID // without FHIR itself; a version can be a pattern such as 1.0.x
	Sum          [sha256.Size]byte
	path         string
}

// Definition is one profile, extension or other structure, value set, code system or search parameter.
type Definition struct {
	Kind    string // StructureDefinition, ValueSet, CodeSystem or SearchParameter
	URL     string
	Version string
	Type    string // for a StructureDefinition, what it describes, such as Patient
	Content []byte // the JSON as it was published
	Skipped string // why it can't be used; then only Name is set
	Name    string // the file it was in
}

var kinds = []string{"StructureDefinition", "ValueSet", "CodeSystem", "SearchParameter"}

// Open reads what a package says about itself. It refuses packages for other versions of FHIR.
func Open(filePath string) (*File, error) {
	f, err := open(filePath)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path.Base(filePath), err)
	}
	return f, nil
}

func open(filePath string) (*File, error) {
	var about *struct {
		Name, Version, Title string
		FHIRVersions         []string          `json:"fhirVersions"`
		OldFHIRVersions      []string          `json:"fhir-version-list"`
		Dependencies         map[string]string `json:"dependencies"`
	}
	f := &File{path: filePath}
	for file, err := range f.files() {
		if err != nil {
			return nil, err
		}
		if file.name != "package.json" {
			continue
		}
		if err := json.Unmarshal(file.content, &about); err != nil {
			return nil, errors.New("its package.json can't be read")
		}
		break
	}
	if about == nil {
		return nil, errors.New("this is not a FHIR package: it has no package/package.json")
	}
	f.ID, f.Title = ID{about.Name, about.Version}, about.Title
	if !f.valid() {
		return nil, errors.New("its package.json has no valid name and version")
	}
	if f.Name == core {
		return nil, errors.New("FHIR R4 itself is built in and can't be added")
	}

	versions := append(about.FHIRVersions, about.OldFHIRVersions...)
	if v := about.Dependencies[core]; len(versions) == 0 && v != "" {
		versions = []string{v}
	}
	i := slices.IndexFunc(versions, func(v string) bool { return strings.HasPrefix(v, "4.0.") })
	if i < 0 {
		return nil, fmt.Errorf("%s is for FHIR version %q, and OpenFMR uses R4 (4.0.1)", f.ID, strings.Join(versions, ", "))
	}
	f.FHIRVersion = versions[i]

	for _, name := range slices.Sorted(maps.Keys(about.Dependencies)) {
		d := ID{name, about.Dependencies[name]}
		if !d.valid() {
			return nil, fmt.Errorf("%s has a dependency without a valid name and version", f.ID)
		}
		if d.Name != core {
			f.Dependencies = append(f.Dependencies, d)
		}
	}

	r, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return nil, err
	}
	f.Sum = [sha256.Size]byte(h.Sum(nil))
	return f, nil
}

// Definitions reads the definitions one by one, because all of them together can be large.
func (f *File) Definitions() iter.Seq2[Definition, error] {
	return func(yield func(Definition, error) bool) {
		for file, err := range f.files() {
			if err != nil {
				yield(Definition{}, fmt.Errorf("%s: %w", f.ID, err))
				return
			}
			if file.name == "package.json" {
				continue
			}
			if d := definition(file); d != nil && !yield(*d, nil) {
				return
			}
		}
	}
}

// definition returns nil for files of other kinds, such as examples.
func definition(file packed) *Definition {
	var r struct {
		ResourceType, URL, Version string
		Type                       json.RawMessage // text only in the kinds we need
	}
	if !utf8.Valid(file.content) || json.Unmarshal(file.content, &r) != nil {
		// Without a kind it can't be ruled out that this one matters.
		return &Definition{Name: file.name, Skipped: "is not valid JSON"}
	}
	if !slices.Contains(kinds, r.ResourceType) {
		return nil
	}
	if r.URL == "" {
		return &Definition{Name: file.name, Skipped: "has no url, so nothing can refer to it"}
	}
	d := &Definition{Kind: r.ResourceType, URL: r.URL, Version: r.Version, Content: file.content, Name: file.name}
	if d.Kind == "StructureDefinition" && json.Unmarshal(r.Type, &d.Type) != nil {
		return &Definition{Name: file.name, Skipped: "does not say which type it describes"}
	}
	return d
}

type packed struct {
	name    string
	content []byte
}

// files returns the JSON files directly in the folder "package". Examples and other extras are in
// folders below it. Nothing is written to disk, so names in the archive can't do harm.
func (f *File) files() iter.Seq2[packed, error] {
	return func(yield func(packed, error) bool) {
		r, err := os.Open(f.path)
		if err != nil {
			yield(packed{}, err)
			return
		}
		defer r.Close()
		z, err := gzip.NewReader(r)
		if err != nil {
			yield(packed{}, errors.New("this is not a .tgz file"))
			return
		}
		limited := &io.LimitedReader{R: z, N: maxUnpacked}
		t := tar.NewReader(limited)
		for {
			h, err := t.Next()
			if err == io.EOF && limited.N > 0 {
				return
			}
			var content []byte
			if err == nil {
				dir, name := path.Split(strings.TrimPrefix(h.Name, "./"))
				if h.Typeflag != tar.TypeReg || dir != "package/" || path.Ext(name) != ".json" || name[0] == '.' {
					continue
				}
				if h.Size > maxFile {
					yield(packed{}, fmt.Errorf("the file %s in it is too large", name))
					return
				}
				content, err = io.ReadAll(t)
				if err == nil {
					if !yield(packed{name, bytes.TrimPrefix(content, []byte("\uFEFF"))}, nil) {
						return
					}
					continue
				}
			}
			if limited.N <= 0 {
				err = errors.New("it is too large when unpacked")
			} else {
				err = fmt.Errorf("the file is damaged or incomplete: %w", err)
			}
			yield(packed{}, err)
			return
		}
	}
}

// Resolve returns which of the versions meets a dependency, or "" if none does. The dependency
// names one version, or the newest correction of a release: 1.0.x.
func Resolve(want string, versions []string) string {
	if slices.Contains(versions, want) {
		return want
	}
	prefix, ok := strings.CutSuffix(want, ".x")
	if !ok {
		return ""
	}
	best, bestPatch := "", -1
	for _, v := range versions {
		rest, ok := strings.CutPrefix(v, prefix+".")
		// A version such as 1.0.2-ballot is a draft, and is only used when it is named.
		if patch, err := strconv.Atoi(rest); ok && err == nil && patch > bestPatch {
			best, bestPatch = v, patch
		}
	}
	return best
}
