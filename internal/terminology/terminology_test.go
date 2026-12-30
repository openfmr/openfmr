package terminology

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openfmr/openfmr/internal/fhir"
)

func ask(c *Client, q fhir.Question) fhir.Answer {
	r := c.Round(1)
	r.Ask(q)
	r.Fetch(context.Background())
	return r.Ask(q)
}

func TestAnswers(t *testing.T) {
	var asked atomic.Int32
	mux := http.NewServeMux()
	answer := func(w http.ResponseWriter, body string) { asked.Add(1); fmt.Fprint(w, body) }
	mux.HandleFunc("GET /fhir/CodeSystem/$validate-code", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer key" {
			t.Error("no token")
		}
		switch code := r.FormValue("code"); code {
		case "right":
			answer(w, `{"resourceType":"Parameters","parameter":[{"name":"result","valueBoolean":true}]}`)
		case "none":
			w.WriteHeader(404)
		case "odd":
			answer(w, `{"resourceType":"Parameters","parameter":[{"name":"result","valueString":"false"}]}`)
		case "issue":
			answer(w, `{"resourceType":"Parameters","parameter":[{"name":"result","valueBoolean":false},{"name":"issues","resource":{"resourceType":"OperationOutcome","issue":[{"code":"not-found"}]}}]}`)
		default:
			answer(w, `{"resourceType":"Parameters","parameter":[{"name":"result","valueBoolean":false}]}`)
		}
	})
	mux.HandleFunc("GET /fhir/ValueSet/$validate-code", func(w http.ResponseWriter, r *http.Request) {
		answer(w, fmt.Sprintf(`{"resourceType":"Parameters","parameter":[{"name":"result","valueBoolean":%t}]}`, r.FormValue("code") == "in" && r.FormValue("system") == "http://known" && r.FormValue("url") != "http://broken"))
	})
	mux.HandleFunc("GET /fhir/ValueSet/$expand", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("url") == "http://unlisted" {
			w.WriteHeader(422)
			return
		}
		fmt.Fprint(w, `{"resourceType":"ValueSet","expansion":{"contains":[{"system":"http://known","code":"group","abstract":true,"contains":[{"system":"http://known","code":"in"}]}]}}`)
	})
	mux.HandleFunc("GET /fhir/CodeSystem/$subsumes", func(w http.ResponseWriter, r *http.Request) {
		answer(w, `{"resourceType":"Parameters","parameter":[{"name":"outcome","valueCode":"`+map[string]string{"parent": "subsumes", "child": "subsumed-by", "other": "not-subsumed"}[r.FormValue("codeA")]+`"}]}`)
	})
	has := func(w http.ResponseWriter, r *http.Request) {
		switch url := r.FormValue("url"); url {
		case "http://known", "http://set", "http://broken", "http://unlisted":
			fmt.Fprintf(w, `{"resourceType":"Bundle","entry":[{"resource":{"url":%q,"content":"complete"}}]}`, url)
		case "http://part":
			fmt.Fprint(w, `{"resourceType":"Bundle","entry":[{"resource":{"url":"http://part","content":"fragment"}}]}`)
		default:
			fmt.Fprint(w, `{"resourceType":"Bundle"}`)
		}
	}
	mux.HandleFunc("GET /fhir/CodeSystem", has)
	mux.HandleFunc("GET /fhir/ValueSet", has)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c, err := New(srv.URL+"/fhir/", "key", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		q    fhir.Question
		want fhir.Answer
	}{
		{fhir.Question{System: "http://known", Code: "right"}, fhir.Yes},
		{fhir.Question{System: "http://known", Code: "wrong"}, fhir.No},
		{fhir.Question{System: "http://known", Code: "a b&c=d"}, fhir.No},
		{fhir.Question{System: "http://known", Code: "none"}, fhir.Unknown},
		{fhir.Question{System: "http://known", Code: "odd"}, fhir.Unknown},
		{fhir.Question{System: "http://known", Code: "issue"}, fhir.Unknown},
		{fhir.Question{System: "http://part", Code: "wrong"}, fhir.Unknown},
		{fhir.Question{System: "http://unknown", Code: "wrong"}, fhir.Unknown},
		{fhir.Question{System: "http://known", Code: strings.Repeat("x", 300)}, fhir.Unknown},
		{fhir.Question{System: "http://known", Code: "in", ValueSet: "http://set"}, fhir.Yes},
		{fhir.Question{System: "http://known", Code: "out", ValueSet: "http://set"}, fhir.No},
		{fhir.Question{System: "http://unknown", Code: "out", ValueSet: "http://set"}, fhir.Unknown},
		// HAPI FHIR says no to all codes, also those in it, when it can't work out the value set.
		{fhir.Question{System: "http://known", Code: "in", ValueSet: "http://broken"}, fhir.Unknown},
		{fhir.Question{System: "http://known", Code: "out", ValueSet: "http://unlisted"}, fhir.Unknown},
		{fhir.Question{System: "http://known", Code: "out", ValueSet: "http://other"}, fhir.Unknown},
		{fhir.Question{System: "http://known", Code: "x", Parent: "parent"}, fhir.Yes},
		{fhir.Question{System: "http://known", Code: "x", Parent: "child"}, fhir.No},
		{fhir.Question{System: "http://known", Code: "x", Parent: "other"}, fhir.No},
		{fhir.Question{System: "http://known", Code: "x", Parent: "nothing"}, fhir.Unknown},
	} {
		if got := ask(c, tt.q); got != tt.want {
			t.Errorf("%+v: %v, want %v", tt.q, got, tt.want)
		}
		before := asked.Load()
		if got := ask(c, tt.q); got != tt.want || asked.Load() != before {
			t.Errorf("%+v: %v the second time, asked again: %t", tt.q, got, asked.Load() != before)
		}
	}

	// A record can't make the server ask without end.
	before := asked.Load()
	r := c.Round(1)
	for i := range 1000 {
		r.Ask(fhir.Question{System: "http://known", Code: fmt.Sprint("many", i)})
	}
	r.Fetch(t.Context())
	if n := asked.Load() - before; n != maxQuestions {
		t.Errorf("asked %d questions", n)
	}
	if r.Fetch(t.Context()) {
		t.Error("the same questions were asked again")
	}
}

// While the terminology server has a problem, nobody waits for it again and again.
func TestFailures(t *testing.T) {
	defer func(a, b time.Duration) { Timeout, Pause = a, b }(Timeout, Pause)
	Timeout, Pause = 200*time.Millisecond, 400*time.Millisecond
	for name, handler := range map[string]http.HandlerFunc{
		"status":   func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) },
		"no login": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) },
		"not JSON": func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<html>") },
		"redirect": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/x", 302) },
		"slow":     func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
		"closed":   nil,
	} {
		t.Run(name, func(t *testing.T) {
			var asked atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked.Add(1); handler(w, r) }))
			defer srv.Close()
			if handler == nil {
				srv.Close()
			}
			logs := &bytes.Buffer{}
			c, err := New(srv.URL, "", slog.New(slog.NewTextHandler(logs, nil)))
			if err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			for i := range 20 {
				if a := ask(c, fhir.Question{System: "http://x", Code: fmt.Sprint("private", i)}); a != fhir.Unknown {
					t.Errorf("answer %v", a)
				}
			}
			if d := time.Since(began); d > 2*time.Second || asked.Load() > 4 {
				t.Errorf("20 questions took %s and asked %d times", d, asked.Load())
			}
			if s := logs.String(); s == "" || strings.Contains(s, "private") {
				t.Errorf("log: %s", s)
			}
		})
	}
}

// A server can say no to a right code while it loads the code system. That must not last.
func TestNoIsForgotten(t *testing.T) {
	if keep(fhir.No) > 10*time.Minute || keep(fhir.Yes) < time.Hour {
		t.Errorf("no is kept for %s, yes for %s", keep(fhir.No), keep(fhir.Yes))
	}
}

// One operation that fails doesn't stop the others.
func TestOneOperationFails(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "$subsumes") {
			asked.Add(1)
			w.WriteHeader(500)
			return
		}
		fmt.Fprint(w, `{"resourceType":"Parameters","parameter":[{"name":"result","valueBoolean":true}]}`)
	}))
	defer srv.Close()
	c, err := New(srv.URL, "", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if a := ask(c, fhir.Question{System: "http://x", Code: fmt.Sprint(i), Parent: "p"}); a != fhir.Unknown {
			t.Errorf("under a code: %v", a)
		}
		if a := ask(c, fhir.Question{System: "http://x", Code: fmt.Sprint(i)}); a != fhir.Yes {
			t.Errorf("the code itself: %v", a)
		}
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("asked %d times for what does not work", n)
	}
}

func TestAddress(t *testing.T) {
	for _, tt := range []struct {
		base, token string
		ok          bool
	}{
		{"https://x.org/fhir", "key", true}, {"http://terminology:8080/fhir", "", true}, {"http://127.0.0.1:1/fhir", "key", true},
		{"http://x.org/fhir", "key", false}, {"x.org", "", false}, {"ftp://x.org", "", false}, {"https://u:p@x.org", "", false}, {"https://x.org?a=b", "", false},
	} {
		if _, err := New(tt.base, tt.token, nil); (err == nil) != tt.ok {
			t.Errorf("%s with token %q: %v", tt.base, tt.token, err)
		}
	}
}
