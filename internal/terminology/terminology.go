// Package terminology asks a FHIR terminology server about codes, such as those of SNOMED CT, LOINC
// and ICD. It sends codes and the names of code lists, and nothing about the record or who asks.
package terminology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/openfmr/openfmr/internal/fhir"
)

const (
	maxQuestions = 200 // for each record; the others stay unknown
	atOnce       = 8
	maxAnswer    = 4 << 20
	maxCached    = 100000

	keepAnswer  = 24 * time.Hour
	keepUnknown = time.Hour
)

// Timeout is how long all questions of one round may take. Pause is how long nothing is asked after
// the server did not answer, so that saving does not become slow each time.
var (
	Timeout = 5 * time.Second
	Pause   = 30 * time.Second
)

// Client asks one terminology server, and remembers the answers.
type Client struct {
	base, token string
	http        *http.Client
	log         *slog.Logger

	mu      sync.Mutex
	cache   map[fhir.Question]entry
	systems map[string]entry // whether the server has a code system
	paused  time.Time        // until then
}

type entry struct {
	answer fhir.Answer
	until  time.Time
}

// New returns a client for the FHIR address of a terminology server. The token may be empty.
func New(base, token string, log *slog.Logger) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("must be a web address, such as https://terminology.example.org/fhir")
	}
	ip := net.ParseIP(u.Hostname())
	if token != "" && u.Scheme != "https" && u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, errors.New("must use https, because a token is sent")
	}
	return &Client{
		base: strings.TrimRight(base, "/"), token: token, log: log,
		http:  &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		cache: map[fhir.Question]entry{}, systems: map[string]entry{},
	}, nil
}

// Round has the answers for one request, and collects the questions that have none yet. Checking a
// record never waits for the network: check it, call [Round.Fetch], and check it again.
type Round struct {
	client  *Client
	max     int
	answers map[fhir.Question]fhir.Answer
	missing []fhir.Question
}

// Round starts a round for a number of records.
func (c *Client) Round(records int) *Round {
	return &Round{client: c, max: records * maxQuestions, answers: map[fhir.Question]fhir.Answer{}}
}

// Ask implements [fhir.Terminology].
func (r *Round) Ask(q fhir.Question) fhir.Answer {
	if a, ok := r.answers[q]; ok {
		return a
	}
	r.answers[q] = fhir.Unknown
	if len(r.answers) <= r.max && len(q.Code) <= 200 && len(q.System)+len(q.ValueSet) <= 2000 && len(q.Parent) <= 200 {
		r.missing = append(r.missing, q)
	}
	return fhir.Unknown
}

// Fetch finds the answers to new questions. It returns false if there were none.
func (r *Round) Fetch(ctx context.Context) bool {
	if len(r.missing) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	var mu sync.Mutex
	var wait sync.WaitGroup
	free := make(chan struct{}, atOnce)
	for _, q := range r.missing {
		free <- struct{}{}
		wait.Go(func() {
			defer func() { <-free }()
			a := r.client.answer(ctx, q)
			mu.Lock()
			defer mu.Unlock()
			r.answers[q] = a
		})
	}
	wait.Wait()
	r.missing = nil
	return true
}

func (c *Client) answer(ctx context.Context, q fhir.Question) fhir.Answer {
	now := time.Now()
	c.mu.Lock()
	e, ok := c.cache[q]
	paused := now.Before(c.paused)
	c.mu.Unlock()
	if ok && now.Before(e.until) {
		return e.answer
	}
	if paused {
		return fhir.Unknown
	}
	a, err := c.find(ctx, q)
	if err != nil {
		c.failed(err)
		return fhir.Unknown
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cache) >= maxCached {
		c.cache = map[fhir.Question]entry{} // simple, and rare
	}
	c.cache[q] = entry{a, now.Add(keep(a))}
	return a
}

func keep(a fhir.Answer) time.Duration {
	if a == fhir.Unknown {
		return keepUnknown
	}
	return keepAnswer
}

func (c *Client) failed(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if errors.Is(err, context.Canceled) || time.Now().Before(c.paused) {
		return // the caller left, or it is in the log already
	}
	c.paused = time.Now().Add(Pause)
	c.log.Error("the terminology server did not answer, so codes are not checked for a while", "error", err)
}

func (c *Client) find(ctx context.Context, q fhir.Question) (fhir.Answer, error) {
	path, form := "CodeSystem/$validate-code", url.Values{"url": {q.System}, "code": {q.Code}}
	switch {
	case q.ValueSet != "":
		path, form = "ValueSet/$validate-code", url.Values{"url": {q.ValueSet}, "system": {q.System}, "code": {q.Code}}
	case q.Parent != "":
		path, form = "CodeSystem/$subsumes", url.Values{"system": {q.System}, "codeA": {q.Parent}, "codeB": {q.Code}}
	}
	var p struct {
		ResourceType string
		Parameter    []struct {
			Name         string
			ValueBoolean *bool
			ValueCode    string
			Resource     struct{ Issue []struct{ Code string } }
		}
	}
	if ok, err := c.get(ctx, path, form, &p); err != nil || !ok || p.ResourceType != "Parameters" {
		return fhir.Unknown, err
	}
	result := fhir.Unknown
	for _, x := range p.Parameter {
		switch {
		case x.Name == "result" && q.Parent == "" && x.ValueBoolean != nil:
			result = fhir.No
			if *x.ValueBoolean {
				result = fhir.Yes
			}
		case x.Name == "outcome" && q.Parent != "":
			switch x.ValueCode {
			case "subsumes", "equivalent":
				result = fhir.Yes
			case "subsumed-by", "not-subsumed":
				result = fhir.No
			}
		}
	}
	if result != fhir.No {
		return result, nil
	}
	// Many servers also say no when they don't have the code system or the value set. That must not
	// make a right code look wrong.
	for _, x := range p.Parameter {
		if x.Name == "x-caused-by-unknown-system" || x.Name == "x-unknown-system" {
			return fhir.Unknown, nil
		}
		for _, i := range x.Resource.Issue {
			if i.Code == "not-found" || i.Code == "not-supported" {
				return fhir.Unknown, nil
			}
		}
	}
	has, err := c.has(ctx, "CodeSystem", q.System)
	if err == nil && has && q.ValueSet != "" {
		has, err = c.has(ctx, "ValueSet", q.ValueSet)
	}
	if err != nil || !has {
		return fhir.Unknown, err
	}
	return fhir.No, nil
}

// has reports whether the server says that it has all of a code system, or a value set.
func (c *Client) has(ctx context.Context, typ, address string) (bool, error) {
	key := typ + " " + address
	c.mu.Lock()
	e, ok := c.systems[key]
	c.mu.Unlock()
	if ok && time.Now().Before(e.until) {
		return e.answer == fhir.Yes, nil
	}
	var b struct {
		Entry []struct {
			Resource struct{ URL, Content string }
		}
	}
	// Without _summary, which would leave out content on some servers.
	ok, err := c.get(ctx, typ, url.Values{"url": {address}, "_elements": {"url,content"}, "_count": {"20"}}, &b)
	if err != nil {
		return false, err
	}
	a := fhir.Unknown
	for _, e := range b.Entry {
		if ok && e.Resource.URL == address && (typ == "ValueSet" || e.Resource.Content == "complete") {
			a = fhir.Yes
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.systems) >= maxCached {
		c.systems = map[string]entry{}
	}
	c.systems[key] = entry{a, time.Now().Add(keepUnknown)}
	return a == fhir.Yes, nil
}

// get returns false if the server understood but has no answer. Errors never have the address that was
// asked for, because a code can say something about a patient.
func (c *Client) get(ctx context.Context, path string, form url.Values, into any) (bool, error) {
	r, err := http.NewRequestWithContext(ctx, "GET", c.base+"/"+path+"?"+form.Encode(), nil)
	if err != nil {
		return false, errors.New("the address is not valid")
	}
	r.Header.Set("Accept", "application/fhir+json")
	r.Header.Set("User-Agent", "OpenFMR")
	if c.token != "" {
		r.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.http.Do(r)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		return false, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	switch {
	case err != nil:
		return false, errors.New("the answer could not be read")
	case res.StatusCode == 400 || res.StatusCode == 404 || res.StatusCode == 410 || res.StatusCode == 422:
		return false, nil
	case res.StatusCode != 200:
		return false, fmt.Errorf("it answered with status %d", res.StatusCode)
	case json.Unmarshal(body, into) != nil:
		return false, errors.New("the answer is not JSON as expected")
	}
	return true, nil
}
