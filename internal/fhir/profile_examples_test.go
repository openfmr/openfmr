package fhir_test

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/openfmr/openfmr/internal/fhir"
)

// folder is a Library made from the .tgz files in a folder.
type folder struct {
	raw      map[string][]byte // by kind and url
	profiles map[string]*fhir.Profile
	sets     map[string]*fhir.ValueSet
	systems  map[string]*fhir.CodeSystem
}

func cached[T any](cache map[string]*T, raw map[string][]byte, kind, url string, read func([]byte) (*T, error)) (*T, error) {
	url, _, _ = strings.Cut(url, "|")
	if v, ok := cache[url]; ok {
		return v, nil
	}
	b := raw[kind+" "+url]
	if b == nil {
		return nil, nil
	}
	v, err := read(b)
	cache[url] = v
	return v, err
}

func (f *folder) Profile(url string) (*fhir.Profile, error) {
	return cached(f.profiles, f.raw, "StructureDefinition", url, func(b []byte) (*fhir.Profile, error) { return fhir.ReadProfile(b), nil })
}
func (f *folder) ValueSet(url string) (*fhir.ValueSet, error) {
	return cached(f.sets, f.raw, "ValueSet", url, fhir.ReadValueSet)
}
func (f *folder) CodeSystem(url string) (*fhir.CodeSystem, error) {
	return cached(f.systems, f.raw, "CodeSystem", url, fhir.ReadCodeSystem)
}

// readPackage calls yield for each JSON file in a package.
func readPackage(t *testing.T, path string, yield func(name string, b []byte)) {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	r := tar.NewReader(z)
	for {
		h, err := r.Next()
		if err == io.EOF {
			return
		} else if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(h.Name, ".json") {
			b, err := io.ReadAll(r)
			if err != nil {
				t.Fatal(err)
			}
			yield(h.Name, b)
		}
	}
}

// TestPackageExamples checks the examples in published packages against the profiles they name.
// It needs OPENFMR_FHIR_PACKAGES, a folder with the .tgz files of the packages and what they depend on.
func TestPackageExamples(t *testing.T) {
	dir := os.Getenv("OPENFMR_FHIR_PACKAGES")
	if dir == "" {
		t.Skip("OPENFMR_FHIR_PACKAGES is not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.tgz"))
	library := &folder{map[string][]byte{}, map[string]*fhir.Profile{}, map[string]*fhir.ValueSet{}, map[string]*fhir.CodeSystem{}}
	examples := map[string][]byte{}
	follows := map[string]string{} // the profile of an example that does not name one itself
	for _, path := range files {
		readPackage(t, path, func(name string, b []byte) {
			if strings.Contains(name, "/example") {
				examples[filepath.Base(path)+" "+filepath.Base(name)] = b
				return
			}
			var o struct {
				ResourceType, URL string
				Definition        struct {
					Resource []struct {
						Reference        struct{ Reference string }
						ExampleCanonical string
					}
				}
			}
			if json.Unmarshal(b, &o) == nil && o.URL != "" {
				library.raw[o.ResourceType+" "+o.URL] = b
				for _, r := range o.Definition.Resource {
					if r.ExampleCanonical != "" {
						follows[filepath.Base(path)+" "+strings.Replace(r.Reference.Reference, "/", "-", 1)+".json"] = r.ExampleCanonical
					}
				}
			}
		})
	}
	names := make([]string, 0, len(examples))
	for name := range examples {
		names = append(names, name)
	}
	sort.Strings(names)
	checked, clean, unchecked := map[string]int{}, map[string]int{}, map[string]int{}
	var slowest time.Duration
	sabotaged := 0
	for _, name := range names {
		o, err := fhir.Parse(examples[name])
		if err != nil {
			continue
		}
		var urls []string
		if url := follows[name]; url != "" {
			urls = []string{url}
		}
		if len(urls)+len(fhir.Claims(o)) == 0 {
			continue
		}
		pack, _, _ := strings.Cut(name, " ")
		typ, _ := o["resourceType"].(string)
		if issues := fhir.Validate(typ, o); len(issues) > 0 {
			t.Logf("%s breaks FHIR itself: %v", name, issues[0])
			continue
		}
		start := time.Now()
		found, err := fhir.CheckProfiles(o, urls, library, nil)
		slowest = max(slowest, time.Since(start))
		if err != nil {
			t.Fatal(name, err)
		}
		checked[pack]++
		broken := false
		for _, f := range found {
			switch f.Level {
			case fhir.Broken:
				broken = true
				t.Logf("%s: %s %s", name, f.Path, f.Message)
			case fhir.Unchecked:
				unchecked[f.Message]++
			}
		}
		if broken {
			continue
		}
		clean[pack]++
		// Without an element that the profile requires, it must complain.
		meta, _ := o["meta"].(fhir.Object)
		claimed, _ := meta["profile"].([]any)
		for _, url := range claimed {
			urls = append(urls, url.(string))
		}
		for _, url := range urls {
			for _, element := range required(t, library, url) {
				value := o[element]
				if value == nil {
					continue
				}
				id := o["_"+element]
				delete(o, element)
				delete(o, "_"+element)
				if len(fhir.Validate(typ, o)) == 0 {
					sabotaged++
					found, _ := fhir.CheckProfiles(o, urls, library, nil)
					if len(found) == 0 || found[0].Level != fhir.Broken {
						t.Errorf("%s without %s still follows %s", name, element, url)
					}
				}
				o[element] = value
				if id != nil {
					o["_"+element] = id
				}
			}
		}
	}
	for pack, n := range checked {
		t.Logf("%s: %d of %d examples follow their profiles", pack, clean[pack], n)
	}
	for message, n := range unchecked {
		t.Logf("unchecked %d: %s", n, message)
	}
	t.Logf("slowest: %v; noticed %d missing elements", slowest, sabotaged)
}

// required reads the elements that a profile requires at the top, without using the code being tested.
func required(t *testing.T, library *folder, url string) (names []string) {
	url, _, _ = strings.Cut(url, "|")
	var o struct {
		Snapshot struct {
			Element []struct {
				Path, SliceName string
				Min             int
			}
		}
	}
	b := library.raw["StructureDefinition "+url]
	if b == nil {
		return nil
	}
	if err := json.Unmarshal(b, &o); err != nil {
		t.Fatal(err)
	}
	for _, e := range o.Snapshot.Element {
		if parts := strings.Split(e.Path, "."); len(parts) == 2 && e.Min > 0 && e.SliceName == "" {
			names = append(names, parts[1])
		}
	}
	return names
}
