package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openfmr/openfmr/internal/devlogin"
	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/store"
	"github.com/openfmr/openfmr/internal/testdb"
)

type world struct {
	t             *testing.T
	url, token    string
	admins, other *devlogin.Issuer
	pool          *pgxpool.Pool
	app           *store.Store
	logs          *bytes.Buffer
}

func start(t *testing.T) *world {
	t.Helper()
	urls := testdb.New(t)
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	w := &world{t: t, url: srv.URL, logs: &bytes.Buffer{}}
	for path, to := range map[string]**devlogin.Issuer{"/admins": &w.admins, "/other": &w.other} {
		i, err := devlogin.New(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		if err := i.Register(mux); err != nil {
			t.Fatal(err)
		}
		*to = i
	}
	if err := store.PrepareSearch(t.Context(), testdb.Connect(t, urls.Owner), srv.URL, func(string) {}); err != nil {
		t.Fatal(err)
	}
	var err error
	if w.pool, err = pgxpool.New(t.Context(), urls.Owner); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.pool.Close)
	if w.app, err = store.Open(t.Context(), urls.App); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.app.Close)
	New(w.pool, Login{srv.URL + "/admins", devlogin.Audience}, slog.New(slog.NewTextHandler(w.logs, nil))).Register(mux)
	w.token = w.tokenOf(w.admins, Manage)
	return w
}

func (w *world) tokenOf(i *devlogin.Issuer, scope string) string {
	w.t.Helper()
	s, err := i.Token(map[string]any{"scope": scope, "sub": "boss"})
	if err != nil {
		w.t.Fatal(err)
	}
	return s
}

// do sends a request and checks the status. It returns the answer.
func (w *world) do(status int, method, path, body string) string {
	w.t.Helper()
	r, _ := http.NewRequest(method, w.url+"/admin/v1/"+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+w.token)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != status {
		w.t.Errorf("%s %s: status %d, want %d: %s", method, path, res.StatusCode, status, b)
	}
	return string(b)
}

func (w *world) has(got string, wanted ...string) {
	w.t.Helper()
	for _, want := range wanted {
		if !strings.Contains(got, want) {
			w.t.Errorf("no %s in %s", want, got)
		}
	}
}

func TestManageTenant(t *testing.T) {
	w := start(t)
	w.has(w.do(200, "GET", "tenants", ""), `{"tenants":[]}`)
	w.has(w.do(201, "POST", "tenants", `{"slug":"clinic","name":"City Clinic","timezone":"Asia/Kathmandu"}`),
		`"slug":"clinic"`, `"timezone":"Asia/Kathmandu"`, `"suspended":false`, `"auditDays":0`)
	w.has(w.do(409, "POST", "tenants", `{"slug":"clinic","name":"Again"}`), "already exists")
	for _, body := range []string{``, `[]`, `null`, `{}`, `{"slug":"X","name":"x"}`, `{"slug":"ok"}`, `{"slug":"ok","name":"x","timezone":"Mars"}`,
		`{"slug":"ok","name":"x","timezone":"Local"}`, `{"slug":"ok","name":"x","colour":"red"}`, `{"slug":"ok","name":"a\u0000b"}`} {
		w.do(400, "POST", "tenants", body)
	}
	w.has(w.do(200, "GET", "tenants", ""), `"slug":"clinic"`)
	w.do(404, "GET", "tenants/nobody", "")
	w.do(404, "PATCH", "tenants/nobody", `{"name":"x"}`)

	issuer := w.url + "/other"
	w.do(204, "POST", "tenants/clinic/issuers", `{"issuer":"`+issuer+`","audience":"openfmr"}`)
	w.has(w.do(200, "GET", "tenants/clinic/issuers", ""), `"issuer":"`+issuer+`"`, `"users":"listed"`, `"patientClaim":"patient"`)
	w.do(204, "POST", "tenants/clinic/issuers", `{"issuer":"`+issuer+`","audience":"openfmr","users":"all"}`)
	for _, body := range []string{`{"issuer":"http://example.org","audience":"x"}`, `{"issuer":"https://example.org"}`, `{"issuer":"https://example.org","audience":"x","users":"some"}`} {
		w.do(400, "POST", "tenants/clinic/issuers", body)
	}
	w.do(404, "POST", "tenants/nobody/issuers", `{"issuer":"https://example.org","audience":"x"}`)
	if got := w.do(200, "GET", "tenants/clinic/issuers", ""); strings.Contains(got, "example.org") {
		t.Errorf("a refused login server was saved: %s", got)
	}

	// The FHIR server sees a change at once.
	active := func() bool {
		_, _, err := w.app.LookupIssuer(t.Context(), "clinic", issuer)
		return err == nil
	}
	if !active() {
		t.Error("the tenant can't be used")
	}
	w.has(w.do(200, "PATCH", "tenants/clinic", `{"suspended":true,"auditDays":30}`), `"suspended":true`, `"auditDays":30`, `"name":"City Clinic"`)
	if active() {
		t.Error("a suspended tenant can be used")
	}
	w.do(400, "PATCH", "tenants/clinic", `{"suspended":false,"auditDays":-1}`)
	if active() {
		t.Error("half of a refused change was made")
	}
	w.has(w.do(200, "PATCH", "tenants/clinic", `{"suspended":false,"auditDays":0,"name":"New","refuseProfileErrors":true}`),
		`"suspended":false`, `"auditDays":0`, `"name":"New"`, `"refuseProfileErrors":true`, `"follows":[]`)
	w.has(w.do(200, "PATCH", "tenants/clinic", `{"follows":["http://example.org/server|1.0","https://example.org/b"]}`),
		`"follows":["http://example.org/server|1.0","https://example.org/b"]`, `"name":"New"`)
	for _, bad := range []string{`"x"`, `"ftp://example.org/x"`, `"http://a:b@example.org/x"`, `"http://example.org/a b"`, `"http://example.org/x|"`, `"http://example.org/x","http://example.org/x"`, `"http://example.org/` + strings.Repeat("x", 300) + `"`, `""`} {
		w.do(400, "PATCH", "tenants/clinic", `{"name":"Not saved","follows":[`+bad+`]}`)
	}
	w.has(w.do(200, "PATCH", "tenants/clinic", `{"auditDays":0}`), `"follows":["http://example.org/server|1.0"`, `"name":"New"`)
	w.has(w.do(200, "PATCH", "tenants/clinic", `{"follows":[],"publicMetadata":true}`), `"follows":[]`, `"publicMetadata":true`)
	w.has(w.do(200, "PATCH", "tenants/clinic", `{"publicMetadata":false}`), `"publicMetadata":false`)

	w.has(w.do(200, "GET", "tenants/clinic/emergencies?all=true", ""), `{"emergencies":[]}`)
	w.do(404, "GET", "tenants/clinic/emergencies?after=x", "")
	w.do(404, "PATCH", "tenants/clinic/emergencies/x", `{"reviewed":true,"note":"fine"}`)
	for _, body := range []string{`{}`, `{"note":"x"}`, `{"reviewed":true,"note":"` + strings.Repeat("x", 501) + `"}`} {
		w.do(400, "PATCH", "tenants/clinic/emergencies/x", body)
	}
	w.has(w.do(200, "GET", "packages", ""), `{"packages":[]}`)
	w.has(w.do(200, "GET", "tenants/clinic/packages", ""), `{"packages":[]}`)
	w.has(w.do(200, "GET", "tenants/clinic/search-parameters", ""), `{"searchParameters":[]}`)
	w.do(404, "PUT", "tenants/clinic/packages/a.b@1.0.0", "")
	w.do(404, "DELETE", "tenants/clinic/packages/a.b@1.0.0", "")
	w.do(400, "PUT", "tenants/clinic/packages/x", "")

	w.has(w.do(201, "POST", "tenants/clinic/webhooks", `{"name":"lab","url":"https://lab.example.org/x","types":["Observation"]}`), `"secret":"whsec_`)
	w.do(409, "POST", "tenants/clinic/webhooks", `{"name":"lab","url":"https://lab.example.org/x"}`)
	for _, body := range []string{`{}`, `{"name":"b","url":"http://lab.example.org"}`, `{"name":"b","url":"ftp://x"}`, `{"name":"b","url":"https://u:p@x"}`,
		`{"name":"B","url":"https://x.org"}`, `{"name":"b","url":"https://x.org","types":["Thing"]}`} {
		w.do(400, "POST", "tenants/clinic/webhooks", body)
	}
	if got := w.do(200, "GET", "tenants/clinic/webhooks", ""); strings.Contains(got, "whsec") || !strings.Contains(got, `"types":["Observation"]`) || !strings.Contains(got, `"active":true`) {
		t.Errorf("webhooks %s", got)
	}
	w.do(400, "PATCH", "tenants/clinic/webhooks/lab", `{"url":"http://lab.example.org"}`)
	w.do(204, "PATCH", "tenants/clinic/webhooks/lab", `{"active":false,"types":[]}`)
	w.has(w.do(200, "GET", "tenants/clinic/webhooks", ""), `"types":[]`, `"active":false`, "lab.example.org/x")
	w.do(404, "PATCH", "tenants/clinic/webhooks/no", `{"active":false}`)
	w.do(404, "DELETE", "tenants/clinic/webhooks/no", "")
	w.do(404, "POST", "tenants/clinic/webhooks/no/retry", "")
	w.do(204, "POST", "tenants/clinic/webhooks/lab/retry", "")
	w.do(204, "DELETE", "tenants/clinic/webhooks/lab", "")
	w.has(w.do(200, "GET", "tenants/clinic/webhooks", ""), `{"webhooks":[]}`)

	w.audited("clinic", "tenant-create:1 issuer-set:2 tenant-change:6 webhook-create:1 webhook-change:1 webhook-retry:1 webhook-delete:1")
}

// audited checks how often each action is in the audit, always with the name of the administrator.
func (w *world) audited(slug, want string) {
	w.t.Helper()
	tx, err := w.pool.Begin(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(w.t.Context(), `SELECT set_config('app.tenant_id', tenant_id::text, true) FROM tenant WHERE slug = $1`, slug); err != nil {
		w.t.Fatal(err)
	}
	for _, x := range strings.Fields(want) {
		action, n, _ := strings.Cut(x, ":")
		var got int
		err := tx.QueryRow(w.t.Context(), `SELECT count(*) FROM audit_event WHERE action = $1 AND subject = 'boss' AND issuer = $2 AND source_ip IS NOT NULL AND request_id <> ''`,
			action, w.url+"/admins").Scan(&got)
		if err != nil || fmt.Sprint(got) != n {
			w.t.Errorf("%s: %d in the audit (%v), want %s", action, got, err, n)
		}
	}
}

func TestManageAccess(t *testing.T) {
	w := start(t)
	issuer := w.url + "/other"
	w.do(201, "POST", "tenants", `{"slug":"clinic","name":"x"}`)
	w.do(204, "POST", "tenants/clinic/issuers", `{"issuer":"`+issuer+`","audience":"openfmr"}`)
	tenant, _, err := w.app.LookupIssuer(t.Context(), "clinic", issuer)
	if err != nil {
		t.Fatal(err)
	}
	err = w.app.InTenant(t.Context(), tenant, store.Caller{AllPatients: true}, func(tx *store.Tx) error {
		for _, id := range []string{"p1", "p2"} {
			if _, _, err := tx.Update(t.Context(), "Patient", id, store.Document{Object: fhir.Object{"resourceType": "Patient"}, Values: &search.Values{}}, nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	user := "tenants/clinic/access/user?issuer=" + url.QueryEscape(issuer) + "&user=" + url.QueryEscape("a b&c")
	w.do(404, "GET", user, "")
	w.do(404, "PATCH", user, `{"remove":["p1"]}`)
	w.do(204, "PATCH", user, `{"add":["p1"]}`)
	w.has(w.do(200, "GET", user, ""), `{"allPatients":false,"patients":["p1"]}`)
	for _, body := range []string{`{}`, `{"allPatients":false}`, `{"allPatients":true,"patients":["p1"]}`, `{"patients":["p1","nobody"]}`} {
		w.do(400, "PUT", user, body)
	}
	for _, body := range []string{`{}`, `{"add":[]}`, `{"add":["p2"],"remove":["p1"]}`} {
		w.do(400, "PATCH", user, body)
	}
	w.has(w.do(200, "GET", user, ""), `["p1"]`)
	w.do(204, "PUT", user, `{"patients":["p2"]}`)
	w.has(w.do(200, "GET", user, ""), `["p2"]`)
	w.do(204, "PUT", user, `{"patients":[]}`)
	w.has(w.do(200, "GET", user, ""), `{"allPatients":false,"patients":[]}`)
	w.do(204, "PUT", user, `{"allPatients":true}`)
	w.has(w.do(200, "GET", "tenants/clinic/access", ""), `"user":"a b\u0026c"`, `"allPatients":true`)
	w.do(400, "GET", "tenants/clinic/access?after=x", "")
	w.do(400, "PUT", "tenants/clinic/access/user?issuer="+url.QueryEscape(issuer), `{"allPatients":true}`)
	w.do(400, "PUT", "tenants/clinic/access/user?issuer=https://else.example&user=x", `{"allPatients":true}`)
	w.audited("clinic", "access-add:1 access-set:3 access-show:4 access-list:1")

	// Every entry is on exactly one page.
	conn, err := w.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(t.Context(), `SELECT set_config('app.tenant_id', '1', false)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), `INSERT INTO access_user (tenant_id, issuer, subject, all_patients) SELECT 1, $1, 'u' || n, false FROM generate_series(1, 1500) n`, issuer); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for path := "tenants/clinic/access"; path != ""; {
		var page struct {
			Users []struct{ User string }
			Next  string
		}
		if err := json.Unmarshal([]byte(w.do(200, "GET", path, "")), &page); err != nil {
			t.Fatal(err)
		}
		for _, u := range page.Users {
			seen[u.User]++
		}
		path = ""
		if page.Next != "" {
			path = "tenants/clinic/access?after=" + page.Next
		}
	}
	if len(seen) != 1501 || seen["u1500"] != 1 {
		t.Errorf("listed %d users", len(seen))
	}
}

func TestManageTeams(t *testing.T) {
	w := start(t)
	issuer := w.url + "/other"
	w.do(201, "POST", "tenants", `{"slug":"clinic","name":"x"}`)
	w.do(204, "POST", "tenants/clinic/issuers", `{"issuer":"`+issuer+`","audience":"openfmr","teamClaim":"groups"}`)
	w.do(204, "POST", "tenants/clinic/issuers", `{"issuer":"`+issuer+`","audience":"openfmr"}`) // keeps it
	w.has(w.do(200, "GET", "tenants/clinic/issuers", ""), `"teamClaim":"groups"`)
	tenant, _, err := w.app.LookupIssuer(t.Context(), "clinic", issuer)
	if err != nil {
		t.Fatal(err)
	}
	err = w.app.InTenant(t.Context(), tenant, store.Caller{AllPatients: true}, func(tx *store.Tx) error {
		for _, ref := range []string{"Patient/p1", "Patient/p2", "Location/w", "Organization/o"} {
			typ, id, _ := strings.Cut(ref, "/")
			if _, _, err := tx.Update(t.Context(), typ, id, store.Document{Object: fhir.Object{"resourceType": typ}, Values: &search.Values{}}, nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ward := "tenants/clinic/teams/" + url.PathEscape("ward 3/नेपाल")
	w.has(w.do(200, "GET", "tenants/clinic/teams", ""), `{"teams":[]}`)
	w.do(404, "GET", ward, "")
	w.do(404, "PATCH", ward, `{"addPatients":["p1"]}`)
	w.do(404, "DELETE", ward, "")
	w.do(404, "PUT", "tenants/nobody/teams/x", `{}`)
	for _, body := range []string{``, `{"visit":["Location/no"]}`, `{"visit":["Patient/p1"]}`, `{"visit":"Location/w"}`, `{"careTeam":["Location/w"]}`, `{"organization":["o"]}`,
		`{"keepDays":-1}`, `{"keepDays":366}`, `{"emergencyHours":73}`, `{"emergencyHours":-1}`, `{"users":[]}`} {
		w.do(400, "PUT", ward, body)
	}
	w.has(w.do(200, "GET", "tenants/clinic/teams", ""), `{"teams":[]}`)
	w.do(204, "PUT", ward, `{"visit":["Location/w","Organization/o","Location/w"],"organization":["Organization/o"],"careTeam":["Organization/o"],"keepDays":7,"newPatients":true,"emergencyHours":4}`)
	const rule = `"organization":["Organization/o"],"visit":["Location/w","Organization/o"],"careTeam":["Organization/o"],"keepDays":7,"newPatients":true,"emergencyHours":4`
	w.do(204, "PATCH", ward, `{"addPatients":["p1","p2"],"addUsers":[{"issuer":"`+issuer+`","user":"a"},{"issuer":"`+issuer+`","user":"b"}]}`)
	for _, body := range []string{`{}`, `{"addPatients":["nobody"]}`, `{"removePatients":["p1"],"addPatients":["nobody"]}`, `{"addUsers":[{"issuer":"https://else.example","user":"a"}]}`,
		`{"addUsers":[{"issuer":"` + issuer + `"}]}`} {
		w.do(400, "PATCH", ward, body)
	}
	w.has(w.do(200, "GET", ward, ""), `{"name":"ward 3/नेपाल",`+rule+`,"users":[{"issuer":"`+issuer+`","user":"a"},{"issuer":"`+issuer+`","user":"b"}],"patients":["p1","p2"]}`)
	w.has(w.do(200, "GET", "tenants/clinic/teams", ""), rule+`,"users":2,"patients":2}`)
	// A member uses emergency access, and an administrator looks at it.
	err = w.app.InTenant(t.Context(), tenant, store.Caller{Issuer: issuer, Subject: "a"}, func(tx *store.Tx) error {
		_, _, err := tx.StartEmergency(t.Context(), &store.Emergency{ID: "p2", Reason: "why"}, issuer, "a", "app")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	list := w.do(200, "GET", "tenants/clinic/emergencies", "")
	w.has(list, `"user":"a"`, `"clientId":"app"`, `"patient":"p2"`, `"reason":"why"`, `"reviewed":false`)
	_, id, _ := strings.Cut(list, `"id":"`)
	id, _, _ = strings.Cut(id, `"`)
	w.do(204, "PATCH", "tenants/clinic/emergencies/"+id, `{"reviewed":true,"note":"fine","end":true}`)
	w.has(w.do(200, "GET", "tenants/clinic/emergencies", ""), `{"emergencies":[]}`)
	w.has(w.do(200, "GET", "tenants/clinic/emergencies?all=true", ""), `"reviewed":true`, `"reviewedBy":"boss"`, `"note":"fine"`)
	w.has(w.do(200, "GET", "tenants/clinic/emergencies?all=true&after="+id, ""), `{"emergencies":[]}`)

	w.do(204, "PATCH", ward, `{"removePatients":["p1"],"removeUsers":[{"issuer":"`+issuer+`","user":"a"}]}`)
	w.do(204, "PUT", ward, `{}`) // the lists stay
	w.has(w.do(200, "GET", ward, ""), `"organization":[],"visit":[],"careTeam":[],"keepDays":0,"newPatients":false,"emergencyHours":0,"users":[{"issuer":"`+issuer+`","user":"b"}],"patients":["p2"]}`)
	// Somebody who reaches everybody gains nothing from a team, and removing their entry would surprise.
	w.do(204, "PUT", "tenants/clinic/access/user?issuer="+url.QueryEscape(issuer)+"&user=boss", `{"allPatients":true}`)
	w.do(400, "PATCH", ward, `{"addUsers":[{"issuer":"`+issuer+`","user":"boss"}]}`)
	w.do(204, "DELETE", ward, "")
	w.do(404, "GET", ward, "")
	w.audited("clinic", "team-set:2 team-change:2 team-show:2 team-delete:1")
	w.do(204, "POST", "tenants/clinic/issuers", `{"issuer":"`+issuer+`","audience":"openfmr","teamClaim":""}`)
	w.has(w.do(200, "GET", "tenants/clinic/issuers", ""), `"teamClaim":""`)
}

// Every address refuses everybody but administrators, and is described in the contract.
func TestRoutes(t *testing.T) {
	w := start(t)
	b, err := os.ReadFile("../../api/admin.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]struct {
			Security []map[string][]string
		}
	}
	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	var described, exist []string
	for path, methods := range spec.Paths {
		for method, o := range methods {
			described = append(described, strings.ToUpper(method)+" "+path+" "+o.Security[0]["token"][0])
		}
	}
	good := w.token
	for _, r := range routes {
		exist = append(exist, r.Pattern+" "+r.Scope)
		method, path, _ := strings.Cut(r.Pattern, " ")
		path = strings.NewReplacer("/admin/v1/", "", "{tenant}", "clinic", "{package}", "a.b@1.0.0", "{webhook}", "x", "{team}", "x", "{emergency}", "x").Replace(path)
		for token, status := range map[string]int{
			"":                         401,
			w.tokenOf(w.other, Manage): 401, // a login server that is not the one for administrators
			w.tokenOf(w.admins, "system/*.cruds user/*.cruds"): 403,
		} {
			w.token = token
			w.do(status, method, path, `{}`)
		}
		if r.Scope == Manage {
			w.token = w.tokenOf(w.admins, View)
			w.do(403, method, path, `{}`)
		}
	}
	slices.Sort(described)
	slices.Sort(exist)
	if !slices.Equal(described, exist) {
		t.Errorf("the contract has\n%s\nbut the server has\n%s", strings.Join(described, "\n"), strings.Join(exist, "\n"))
	}
	w.token = w.tokenOf(w.admins, View)
	w.do(200, "GET", "tenants", "")
	wrong, _ := w.admins.Token(map[string]any{"scope": Manage, "aud": "something else"})
	w.token = wrong
	w.do(401, "GET", "tenants", "")
	if strings.Contains(w.logs.String(), good) || strings.Contains(w.logs.String(), wrong) {
		t.Error("a token is in the log")
	}
	w.token = good
	w.do(400, "POST", "tenants", `{"name":"`+strings.Repeat("x", 3<<20)+`"}`)
}
