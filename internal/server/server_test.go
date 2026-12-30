package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/auth"
	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/devlogin"
	"github.com/openfmr/openfmr/internal/server"
	"github.com/openfmr/openfmr/internal/store"
	"github.com/openfmr/openfmr/internal/testdb"
)

// world is a running server with two tenants, "aa" and "bb".
type world struct {
	server *server.Server
	db     *store.Store
	t      testing.TB
	url    string
	issuer *devlogin.Issuer
	token  string
	admin  *pgx.Conn // a superuser, for looking at what was really saved
	logs   *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func start(t testing.TB) *world {
	t.Helper()
	urls := testdb.New(t)
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	issuer, err := devlogin.New(srv.URL + "/dev")
	if err != nil {
		t.Fatal(err)
	}
	if err := issuer.Register(mux); err != nil {
		t.Fatal(err)
	}
	owner := testdb.Connect(t, urls.Owner)
	if err := store.PrepareSearch(t.Context(), owner, srv.URL, func(string) {}); err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"aa", "bb"} {
		if err := database.CreateTenant(t.Context(), owner, slug, slug); err != nil {
			t.Fatal(err)
		}
		if err := database.AddIssuer(t.Context(), owner, slug, srv.URL+"/dev", devlogin.Audience); err != nil {
			t.Fatal(err)
		}
		if err := database.SetIssuerAccess(t.Context(), owner, slug, srv.URL+"/dev", "all", ""); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(t.Context(), urls.App)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	logs := &syncBuffer{}
	t.Cleanup(func() {
		for line := range strings.Lines(logs.String()) {
			if t.Failed() && strings.Contains(line, "level=ERROR") {
				t.Log(line)
			}
		}
	})
	fhirServer := server.New(db, auth.New(db), slog.New(slog.NewTextHandler(logs, nil)), srv.URL, "test")
	fhirServer.Register(mux)

	w := &world{t: t, server: fhirServer, db: db, url: srv.URL, issuer: issuer, logs: logs}
	w.token = w.tokenWith(nil)
	w.admin = testdb.Connect(t, strings.Replace(urls.Owner, database.OwnerRole+":test@", "postgres:test@", 1))
	return w
}

func (w *world) tokenWith(claims map[string]any) string {
	w.t.Helper()
	s, err := w.issuer.Token(claims)
	if err != nil {
		w.t.Fatal(err)
	}
	return s
}

type reply struct {
	*http.Response
	body []byte
}

func (r reply) json(t testing.TB) map[string]any {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(r.body))
	d.UseNumber()
	var o map[string]any
	if err := d.Decode(&o); err != nil {
		t.Fatalf("status %d, body %q: %v", r.StatusCode, r.body, err)
	}
	return o
}

// do sends a request as w.token. Headers are given as "Name: value".
func (w *world) do(method, path, body string, headers ...string) reply {
	w.t.Helper()
	r, err := http.NewRequest(method, w.url+path, strings.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+w.token)
	r.Header.Set("Content-Type", "application/fhir+json")
	for _, h := range headers {
		name, value, _ := strings.Cut(h, ": ")
		r.Header.Set(name, value)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		w.t.Error(err)
		return reply{Response: &http.Response{}}
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		w.t.Error(err)
	}
	return reply{res, b}
}

func (w *world) want(r reply, status int) reply {
	w.t.Helper()
	if r.StatusCode != status {
		w.t.Fatalf("status = %d, want %d; body %s", r.StatusCode, status, r.body)
	}
	return r
}

func (w *world) create(tenant, fields string) string {
	w.t.Helper()
	r := w.want(w.do("POST", "/"+tenant+"/fhir/Patient", `{"resourceType":"Patient"`+fields+`}`), 201)
	return r.json(w.t)["id"].(string)
}

func (w *world) count(sql string, args ...any) (n int) {
	w.t.Helper()
	if err := w.admin.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func TestPatientLifeCycle(t *testing.T) {
	w := start(t)
	res := w.want(w.do("POST", "/aa/fhir/Patient", `{"resourceType":"Patient","id":"ignored","active":true,
		"meta":{"versionId":"99","tag":[{"code":"kept"}]},"name":[{"family":"Sharma"}]}`), 201)
	created := res.json(t)
	id := created["id"].(string)
	meta := created["meta"].(map[string]any)
	path := "/aa/fhir/Patient/" + id
	if id == "ignored" || meta["versionId"] != "1" || meta["tag"] == nil {
		t.Errorf("created = %v", created)
	}
	if got := res.Header.Get("Location"); got != w.url+path+"/_history/1" {
		t.Errorf("Location = %s", got)
	}
	if res.Header.Get("ETag") != `W/"1"` || res.Header.Get("Last-Modified") == "" {
		t.Errorf("headers = %v", res.Header)
	}

	w.want(w.do("GET", path, "", `If-None-Match: W/"1"`), 304)
	w.want(w.do("HEAD", path, ""), 200)
	w.want(w.do("PUT", path, `{"resourceType":"Patient","id":"`+id+`","active":false}`, `If-Match: W/"1"`), 200)
	w.want(w.do("PUT", path, `{"resourceType":"Patient","id":"`+id+`","active":true}`, `If-Match: W/"1"`), 412)
	if got := w.want(w.do("GET", path, ""), 200).json(t); got["active"] != false || got["name"] != nil {
		t.Errorf("after update = %v", got)
	}

	w.want(w.do("DELETE", path, "", `If-Match: W/"1"`), 412)
	if r := w.want(w.do("DELETE", path, ""), 204); r.Header.Get("ETag") != `W/"3"` {
		t.Errorf("delete ETag = %s", r.Header.Get("ETag"))
	}
	if r := w.want(w.do("DELETE", path, ""), 204); r.Header.Get("ETag") != `W/"3"` {
		t.Error("deleting twice made another version")
	}
	w.want(w.do("GET", path, ""), 410)
	w.want(w.do("GET", path+"/_history/3", ""), 410)
	w.want(w.do("GET", path+"/_history/4", ""), 404)
	old := w.want(w.do("GET", path+"/_history/1", ""), 200)
	if !bytes.Equal(old.body, res.body) {
		t.Errorf("version 1 changed:\n%s\n%s", res.body, old.body)
	}

	// Saving again brings the record back, and its history continues.
	w.want(w.do("PUT", path, `{"resourceType":"Patient","id":"`+id+`"}`), 201)
	if n := w.count(`SELECT count(*) FROM resource_compartment`); n != 1 {
		t.Errorf("compartment rows = %d, want 1", n)
	}

	var versions []string
	next := path + "/_history?_count=3"
	for next != "" {
		b := w.want(w.do("GET", next, ""), 200).json(t)
		if fmt.Sprint(b["total"]) != "4" {
			t.Errorf("total = %v", b["total"])
		}
		for _, e := range b["entry"].([]any) {
			e := e.(map[string]any)
			req := e["request"].(map[string]any)
			versions = append(versions, fmt.Sprint(req["method"], e["response"].(map[string]any)["etag"], e["resource"] != nil))
		}
		next = ""
		for _, l := range b["link"].([]any) {
			if l := l.(map[string]any); l["relation"] == "next" {
				next = strings.TrimPrefix(l["url"].(string), w.url)
			}
		}
	}
	if got, want := fmt.Sprint(versions), `[PUTW/"4"true DELETEW/"3"false PUTW/"2"true POSTW/"1"true]`; got != want {
		t.Errorf("history = %s, want %s", got, want)
	}
}

func TestTenantsAreSeparate(t *testing.T) {
	w := start(t)
	id := w.create("aa", "")
	path := "/bb/fhir/Patient/" + id
	for _, r := range []reply{w.do("GET", path, ""), w.do("DELETE", path, ""), w.do("GET", path+"/_history", ""), w.do("GET", path+"/_history/1", "")} {
		w.want(r, 404)
	}
	// The same id in another tenant is a different patient.
	w.want(w.do("PUT", path, `{"resourceType":"Patient","id":"`+id+`","active":false}`), 201)
	if got := w.want(w.do("GET", "/aa/fhir/Patient/"+id, ""), 200).json(t); got["active"] != nil {
		t.Error("tenant bb changed a patient of tenant aa")
	}
	// A link can't reach a patient of another tenant.
	only := w.create("aa", `,"active":true`)
	w.want(w.do("POST", "/bb/fhir/Patient", `{"resourceType":"Patient","link":[{"type":"refer","other":{"reference":"Patient/`+only+`"}}]}`), 422)
}

func TestDecimalsAreKept(t *testing.T) {
	w := start(t)
	id := w.create("aa", `,"extension":[{"url":"http://x","valueDecimal":1.50},{"url":"http://y","valueDecimal":0.010},{"url":"http://z","valueDecimal":12345678901234567890.123456789}]`)
	for _, path := range []string{"", "/_history/1", "/_history"} {
		body := string(w.want(w.do("GET", "/aa/fhir/Patient/"+id+path, ""), 200).body)
		for _, number := range []string{"1.50", "0.010", "12345678901234567890.123456789"} {
			if !strings.Contains(body, number) {
				t.Errorf("%q lost %s: %s", path, number, body)
			}
		}
	}
}

func TestConcurrentUpdates(t *testing.T) {
	w := start(t)
	id := w.create("aa", "")
	path := "/aa/fhir/Patient/" + id
	body := `{"resourceType":"Patient","id":"` + id + `"}`

	send := func(n int, path, body string, headers ...string) map[int]int {
		var mu sync.Mutex
		var wg sync.WaitGroup
		statuses := map[int]int{}
		for range n {
			wg.Go(func() {
				r := w.do("PUT", path, body, headers...)
				mu.Lock()
				defer mu.Unlock()
				statuses[r.StatusCode]++
			})
		}
		wg.Wait()
		return statuses
	}
	if got := send(10, path, body, `If-Match: W/"1"`); got[200] != 1 || got[412] != 9 {
		t.Errorf("with If-Match: %v, want one 200 and nine 412", got)
	}
	if got := send(10, path, body); got[200] != 10 {
		t.Errorf("without If-Match: %v, want ten 200", got)
	}
	if n := w.count(`SELECT count(DISTINCT version_id) FROM resource_version`); n != 12 {
		t.Errorf("versions = %d, want 12", n)
	}
	if got := send(10, "/aa/fhir/Patient/new", `{"resourceType":"Patient","id":"new"}`); got[201] != 1 || got[200] != 9 {
		t.Errorf("creating the same id: %v, want one 201 and nine 200", got)
	}
	// The current row always matches the newest version.
	if n := w.count(`SELECT count(*) FROM resource r WHERE version_id <> (SELECT max(version_id) FROM resource_version v WHERE v.rid = r.rid)
		OR version_id <> (content->'meta'->>'versionId')::int`); n != 0 {
		t.Errorf("%d resources don't match their newest version", n)
	}
}

func TestAudit(t *testing.T) {
	w := start(t)
	id := w.create("aa", "")
	path := "/aa/fhir/Patient/" + id
	w.want(w.do("GET", path, ""), 200)
	w.want(w.do("GET", "/aa/fhir/Patient/none", ""), 404)
	w.want(w.do("PUT", path, `{"resourceType":"Patient","id":"`+id+`","oops":1}`), 422)
	full := w.token
	w.token = w.tokenWith(map[string]any{"scope": "system/Patient.r", "sub": "reader"})
	w.want(w.do("DELETE", path, ""), 403)
	w.token = "bad"
	w.want(w.do("GET", path, ""), 401)
	w.token = full

	rows, _ := w.admin.Query(t.Context(), `
		SELECT concat_ws(' ', e.action, e.outcome, e.subject, e.client_id, host(e.source_ip), e.version_id, p.patient_id = $1)
		FROM audit_event e LEFT JOIN audit_patient p USING (tenant_id, audit_id, occurred_at) ORDER BY occurred_at`, id)
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"create success developer openfmr-dev 127.0.0.1 1 t",
		"read success developer openfmr-dev 127.0.0.1 1 t",
		"read error developer openfmr-dev 127.0.0.1 f",
		"update error developer openfmr-dev 127.0.0.1 t",
		"delete denied reader openfmr-dev 127.0.0.1 t",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if logs := w.logs.String(); !strings.Contains(logs, "login failed") || strings.Contains(logs, full) {
		t.Errorf("security log = %s", logs)
	}
}

// If the audit record can't be saved, nothing is changed and nothing is shown.
func TestNoAuditNoAccess(t *testing.T) {
	w := start(t)
	id := w.create("aa", `,"name":[{"family":"Secret"}]`)
	if _, err := w.admin.Exec(t.Context(), `REVOKE INSERT ON audit_event FROM openfmr_app`); err != nil {
		t.Fatal(err)
	}
	path := "/aa/fhir/Patient/" + id
	for _, r := range []reply{
		w.do("GET", path, ""), w.do("DELETE", path, ""), w.do("GET", path+"/_history", ""), w.do("GET", "/aa/fhir/Patient/none", ""),
		w.do("POST", "/aa/fhir/Patient", `{"resourceType":"Patient"}`),
	} {
		w.want(r, 503)
		if bytes.Contains(r.body, []byte("Secret")) || r.Header.Get("ETag") != "" {
			t.Error("the answer reveals the record")
		}
	}
	if n := w.count(`SELECT count(*) FROM resource_version`); n != 1 {
		t.Errorf("versions = %d, want 1", n)
	}
}

func TestRefusedRequests(t *testing.T) {
	w := start(t)
	id := w.create("aa", "")
	path := "/aa/fhir/Patient/" + id
	good := `{"resourceType":"Patient","id":"` + id + `"}`
	tests := []struct {
		name, method, path, body string
		headers                  []string
		want                     int
	}{
		{"no token", "GET", path, "", []string{"Authorization: "}, 401},
		{"unknown tenant", "GET", "/zz/fhir/Patient/" + id, "", nil, 401},
		{"unknown search", "GET", "/aa/fhir/Patient?nmae=x", "", nil, 400},
		{"unknown type", "GET", "/aa/fhir/Nothing/1", "", nil, 404},
		{"type that is not stored", "GET", "/aa/fhir/Subscription/1", "", nil, 404},
		{"bad id", "GET", "/aa/fhir/Patient/a_b", "", nil, 404},
		{"PATCH", "PATCH", path, "{}", nil, 415},
		{"Turtle wanted", "GET", path, "", []string{"Accept: text/turtle"}, 406},
		{"Turtle wanted by address", "GET", path + "?_format=ttl", "", nil, 406},
		{"Turtle sent", "PUT", path, "", []string{"Content-Type: text/turtle"}, 415},
		{"XML that is not FHIR", "PUT", path, "<Patient/>", []string{"Content-Type: application/fhir+xml"}, 400},
		{"XML in another encoding", "PUT", path, "<Patient/>", []string{"Content-Type: application/xml; charset=iso-8859-1"}, 415},
		{"too much XML", "PUT", path, "<Patient>" + strings.Repeat("x", 3<<20), []string{"Content-Type: application/fhir+xml"}, 413},
		{"bad JSON", "PUT", path, "{", nil, 400},
		{"other id in body", "PUT", path, `{"resourceType":"Patient","id":"x"}`, nil, 400},
		{"no id in body", "PUT", path, `{"resourceType":"Patient"}`, nil, 400},
		{"other type in body", "PUT", path, `{"resourceType":"Group","id":"` + id + `"}`, nil, 422},
		{"bad If-Match", "PUT", path, good, []string{"If-Match: *"}, 400},
		{"If-Match on a new record", "PUT", "/aa/fhir/Patient/new", `{"resourceType":"Patient","id":"new"}`, []string{`If-Match: W/"1"`}, 412},
		{"conditional read", "GET", path, "", []string{"If-None-Exist: identifier=1"}, 400},
		{"too large", "PUT", path, `{"x":"` + strings.Repeat("x", 3<<20) + `"}`, nil, 413},
		{"version zero", "GET", path + "/_history/0", "", nil, 404},
		{"version text", "GET", path + "/_history/x", "", nil, 404},
		{"huge version", "GET", path + "/_history/9223372036854775807", "", nil, 404},
		{"unsupported history option", "GET", path + "/_history?_since=2020", "", nil, 400},
		{"link to nobody", "PUT", path, `{"resourceType":"Patient","id":"` + id + `","link":[{"type":"refer","other":{"reference":"` + w.url + `/aa/fhir/Patient/none"}}]}`, nil, 422},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := w.do(tt.method, tt.path, tt.body, tt.headers...)
			if r.StatusCode != tt.want {
				t.Fatalf("status = %d, want %d; %s", r.StatusCode, tt.want, r.body)
			}
			if r.json(t)["resourceType"] != "OperationOutcome" {
				t.Errorf("body = %s", r.body)
			}
		})
	}
	if n := w.count(`SELECT count(*) FROM resource_version`); n != 1 {
		t.Errorf("a refused request saved something: %d versions", n)
	}
}

func TestScopes(t *testing.T) {
	w := start(t)
	id := w.create("aa", "")
	w.token = w.tokenWith(map[string]any{"scope": "patient/Patient.rs openid"})
	w.want(w.do("GET", "/aa/fhir/Patient/"+id, ""), 403)
	w.token = w.tokenWith(map[string]any{"scope": nil, "scp": []string{"system/Patient.read"}})
	w.want(w.do("GET", "/aa/fhir/Patient/"+id, ""), 200)
	w.want(w.do("PUT", "/aa/fhir/Patient/"+id, `{"resourceType":"Patient","id":"`+id+`"}`), 403)
}

func TestMetadataIsPublic(t *testing.T) {
	w := start(t)
	w.token = ""
	for _, tenant := range []string{"aa", "nobody"} {
		got := w.want(w.do("GET", "/"+tenant+"/fhir/metadata", ""), 200).json(t)
		if got["resourceType"] != "CapabilityStatement" || got["fhirVersion"] != "4.0.1" {
			t.Errorf("metadata = %v", got)
		}
	}
}

func TestMinimalReply(t *testing.T) {
	w := start(t)
	r := w.want(w.do("POST", "/aa/fhir/Patient", `{"resourceType":"Patient"}`, "Prefer: return=minimal"), 201)
	if len(r.body) != 0 || r.Header.Get("Location") == "" {
		t.Errorf("body = %q, headers = %v", r.body, r.Header)
	}
}
