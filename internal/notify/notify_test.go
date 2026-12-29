package notify

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openfmr/openfmr/internal/fhir"
	"github.com/openfmr/openfmr/internal/search"
	"github.com/openfmr/openfmr/internal/store"
	"github.com/openfmr/openfmr/internal/testdb"
)

// The example from the specification.
func TestSignature(t *testing.T) {
	secret, _ := base64.StdEncoding.DecodeString("MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	got := sign(secret, "msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", []byte(`{"test": 2432232314}`))
	if got != "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=" {
		t.Errorf("signature %s", got)
	}
}

// receiver collects what arrives, and answers with a status that a test can change.
type receiver struct {
	mu     sync.Mutex
	status int
	got    []string // such as "Patient/p1/1"
	bodies []string
	bad    int
	secret []byte
}

func (x *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	x.mu.Lock()
	defer x.mu.Unlock()
	if r.Header.Get("webhook-signature") != sign(x.secret, r.Header.Get("webhook-id"), r.Header.Get("webhook-timestamp"), body) {
		x.bad++
	}
	if x.status == 302 {
		http.Redirect(w, r, "/elsewhere", 302)
		return
	}
	w.WriteHeader(x.status)
	if x.status != 200 {
		return
	}
	var m message
	_ = json.Unmarshal(body, &m)
	x.bodies = append(x.bodies, string(body))
	for _, c := range m.Data.Changes {
		name := c.ResourceType + "/" + c.ID + "/" + c.Version
		if c.Deleted {
			name = "-" + name
		}
		x.got = append(x.got, m.Data.Tenant+":"+name)
	}
}

func (x *receiver) set(status int) { x.mu.Lock(); x.status = status; x.mu.Unlock() }
func (x *receiver) list() string   { x.mu.Lock(); defer x.mu.Unlock(); return strings.Join(x.got, " ") }

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s did not happen", what)
		}
	}
}

func TestNotifications(t *testing.T) {
	ctx := t.Context()
	urls := testdb.New(t)
	owner := testdb.Connect(t, urls.Owner)
	if err := store.PrepareSearch(ctx, owner, "", func(string) {}); err != nil {
		t.Fatal(err)
	}
	const issuer = "https://login.example.org"
	for _, slug := range []string{"aa", "bb"} {
		if err := errors.Join(store.CreateTenant(ctx, owner, store.TenantInfo{Slug: slug, Name: slug}),
			store.SetIssuer(ctx, owner, slug, store.IssuerInfo{Issuer: issuer, Audience: "x"})); err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(ctx, urls.App)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tenants := map[string]store.Tenant{}
	for _, slug := range []string{"aa", "bb"} {
		if tenants[slug], _, err = s.LookupIssuer(ctx, slug, issuer); err != nil {
			t.Fatal(err)
		}
	}
	save := func(slug, typ, id string, after error) {
		t.Helper()
		err := s.InTenant(ctx, tenants[slug], store.Caller{AllPatients: true}, func(tx *store.Tx) error {
			_, _, err := tx.Update(ctx, typ, id, store.Document{Object: fhir.Object{"resourceType": typ, "secret": "content"}, Values: &search.Values{}}, nil)
			return errors.Join(err, after)
		})
		if (err != nil) != (after != nil) {
			t.Fatal(err)
		}
	}

	x := &receiver{status: 200}
	srv := httptest.NewServer(x)
	defer srv.Close()
	save("aa", "Patient", "before", nil) // nobody wants to know yet
	if x.secret, err = store.CreateWebhook(ctx, owner, "aa", store.WebhookInfo{Name: "all", URL: srv.URL, Types: []string{"Patient", "Basic"}}); err != nil {
		t.Fatal(err)
	}

	Interval = time.Hour // only the change itself may start it
	defer func(n time.Duration) { Interval = n }(5 * time.Second)
	run, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	logs := &strings.Builder{}
	go func() { Run(run, s, slog.New(slog.NewTextHandler(logs, nil))); close(ended) }()
	defer func() { stop(); <-ended }()

	save("aa", "Patient", "p1", nil)
	save("aa", "Organization", "o", nil) // not one of the types
	save("bb", "Patient", "p1", nil)     // another tenant
	save("aa", "Patient", "undone", errors.New("undo"))
	save("aa", "Patient", "p1", nil)
	err = s.InTenant(ctx, tenants["aa"], store.Caller{AllPatients: true}, func(tx *store.Tx) error { _, err := tx.Delete(ctx, "Patient", "p1", nil); return err })
	if err != nil {
		t.Fatal(err)
	}
	const three = "aa:Patient/p1/1 aa:Patient/p1/2 aa:-Patient/p1/3"
	eventually(t, "three notifications", func() bool { return x.list() == three })
	x.mu.Lock()
	if x.bad != 0 || strings.Contains(strings.Join(x.bodies, ""), "content") {
		t.Errorf("%d bad signatures, bodies %v", x.bad, x.bodies)
	}
	x.mu.Unlock()

	info := func() store.WebhookInfo {
		t.Helper()
		list, err := store.ListWebhooks(ctx, testdb.Connect(t, urls.Owner), "aa")
		if err != nil || len(list) != 1 {
			t.Fatal(list, err)
		}
		return list[0]
	}
	eventually(t, "an empty queue", func() bool { return info().Waiting == 0 })
	if n := audited(t, owner, "p1"); n < 1 {
		t.Error("the audit does not say who was told about p1")
	}

	// A receiver that fails, also by sending us somewhere else. Nothing is lost.
	for i, status := range []int{500, 302} {
		x.set(status)
		save("aa", "Patient", fmt.Sprint("late", i), nil)
		want := fmt.Sprint("the receiver answered with status ", status)
		eventually(t, want, func() bool { return info().LastError == want })
	}
	if got := info(); got.Waiting != 2 || got.Failed != 0 || x.list() != three {
		t.Errorf("%+v, received %s", got, x.list())
	}
	x.set(200)
	if err := store.RetryWebhook(ctx, owner, "aa", "all"); err != nil {
		t.Fatal(err)
	}
	save("aa", "Basic", "wakes", nil)
	eventually(t, "the late ones", func() bool {
		got := x.list()
		return strings.Contains(got, "late0/1") && strings.Contains(got, "late1/1") && strings.Contains(got, "wakes")
	})

	// After three days it gives up, and can be asked to go on.
	x.set(500)
	save("aa", "Patient", "old", nil)
	eventually(t, "a failure", func() bool { return info().LastError != "" })
	age(t, owner, `UPDATE webhook_delivery SET changed_at = now() - interval '4 days', due_at = now()`)
	save("aa", "Patient", "new", nil)
	eventually(t, "giving up", func() bool { i := info(); return i.Failed == 1 && i.Waiting == 1 })

	// One that is not active misses changes. A deleted one leaves nothing behind.
	off := false
	if err := store.ChangeWebhook(ctx, owner, "aa", "all", store.WebhookChange{Active: &off}); err != nil {
		t.Fatal(err)
	}
	save("aa", "Patient", "missed", nil)
	if got := info(); got.Waiting != 1 || got.Failed != 1 {
		t.Errorf("while it is off: %+v", got)
	}
	if err := store.DeleteWebhook(ctx, owner, "aa", "all"); err != nil {
		t.Fatal(err)
	}
	if list, err := s.NotifyingTenants(ctx); err != nil || len(list) != 0 {
		t.Errorf("still notifying: %v %v", list, err)
	}
	if logs.Len() > 0 {
		t.Errorf("log: %s", logs)
	}
}

func inTenantOne(t *testing.T, conn *pgx.Conn, fn func(pgx.Tx) error) {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `SELECT set_config('app.tenant_id', '1', true)`); err != nil {
			return err
		}
		return fn(tx)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func age(t *testing.T, conn *pgx.Conn, sql string) {
	t.Helper()
	inTenantOne(t, conn, func(tx pgx.Tx) error { _, err := tx.Exec(t.Context(), sql); return err })
}

func audited(t *testing.T, conn *pgx.Conn, patient string) (n int) {
	t.Helper()
	inTenantOne(t, conn, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM audit_event JOIN audit_patient USING (tenant_id, audit_id) WHERE action = 'notify' AND subject = 'webhook all' AND patient_id = $1`, patient).Scan(&n)
	})
	return n
}
