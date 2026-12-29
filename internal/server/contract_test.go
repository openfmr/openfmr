package server_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
)

func readContract(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile("../../api/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func fetch(t *testing.T, r *http.Request) (*http.Response, []byte) {
	t.Helper()
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, b
}

// TestSamples checks that the server gives the answers that api/samples.json promises.
func TestSamples(t *testing.T) {
	w := start(t)
	var samples []struct {
		About   string
		Planned bool
		Request struct {
			Method, Path string
			Headers      map[string]string
			Body         json.RawMessage
		}
		Answer struct {
			Status  int
			Headers map[string]string
			Body    any
		}
	}
	readContract(t, "samples.json", &samples)
	for _, s := range samples {
		if s.Planned {
			continue
		}
		r, err := http.NewRequest(s.Request.Method, w.url+"/aa/fhir/"+s.Request.Path, strings.NewReader(string(s.Request.Body)))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+w.token)
		r.Header.Set("Content-Type", "application/fhir+json")
		for k, v := range s.Request.Headers {
			r.Header.Set(k, v)
		}
		res, b := fetch(t, r)
		if res.StatusCode != s.Answer.Status {
			t.Errorf("%s: status %d, want %d: %s", s.About, res.StatusCode, s.Answer.Status, b)
			continue
		}
		for k, v := range s.Answer.Headers {
			if got := res.Header.Get(k); got != v {
				t.Errorf("%s: %s is %q, want %q", s.About, k, got, v)
			}
		}
		if s.Answer.Body == nil {
			continue
		}
		var got any
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		if at := differs("", s.Answer.Body, got); at != "" {
			t.Errorf("%s: differs at %s: %s", s.About, at, b)
		}
	}
}

// differs returns where got is not what the sample shows, or "". Objects may have more in them.
func differs(at string, want, got any) string {
	switch want := want.(type) {
	case map[string]any:
		o, ok := got.(map[string]any)
		if !ok {
			return at
		}
		for k, v := range want {
			if d := differs(at+"."+k, v, o[k]); d != "" {
				return d
			}
		}
		return ""
	case []any:
		list, ok := got.([]any)
		if !ok || len(list) != len(want) {
			return at
		}
		for i := range want {
			if d := differs(fmt.Sprintf("%s[%d]", at, i), want[i], list[i]); d != "" {
				return d
			}
		}
		return ""
	}
	if !reflect.DeepEqual(want, got) {
		return at
	}
	return ""
}

// TestOpenAPI checks that every operation in api/openapi.json exists and answers as it says.
func TestOpenAPI(t *testing.T) {
	w := start(t)
	var spec struct {
		Paths map[string]map[string]struct {
			Responses map[string]any
		}
	}
	readContract(t, "openapi.json", &spec)
	if len(spec.Paths) == 0 {
		t.Fatal("no paths")
	}
	for path, methods := range spec.Paths {
		for method, operation := range methods {
			r, err := http.NewRequest(strings.ToUpper(method), w.url+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			res, b := fetch(t, r)
			if res.StatusCode != 200 || operation.Responses["200"] == nil {
				t.Errorf("%s %s: status %d: %s", method, path, res.StatusCode, b)
			}
		}
	}
}
