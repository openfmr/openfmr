// Package notify tells other programs that a record changed.
//
// Messages follow https://www.standardwebhooks.com, so that receivers can use its libraries.
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/openfmr/openfmr/internal/store"
)

// Interval is how often to look for messages, besides at once after a change that this server saved.
var Interval = 5 * time.Second

// Timeout is how long a receiver may take to answer.
var Timeout = 15 * time.Second

// Secret writes a secret the way the receiver's library expects it.
func Secret(b []byte) string { return "whsec_" + base64.StdEncoding.EncodeToString(b) }

// message is what a receiver gets.
type message struct {
	Type      string        `json:"type"` // always "records.changed"
	Timestamp time.Time     `json:"timestamp"`
	Data      messageChange `json:"data"`
}

type messageChange struct {
	Tenant  string   `json:"tenant"`
	Webhook string   `json:"webhook"`
	Changes []change `json:"changes"`
}

type change struct {
	ResourceType string    `json:"resourceType"`
	ID           string    `json:"id"`
	Version      string    `json:"versionId"` // text, as in FHIR
	Deleted      bool      `json:"deleted"`
	Time         time.Time `json:"lastUpdated"`
}

// Run sends messages until ctx is cancelled. Several servers can do it at the same time.
func Run(ctx context.Context, s *store.Store, log *slog.Logger) {
	client := &http.Client{
		Timeout: Timeout,
		// A redirect could lead anywhere, and nobody has agreed to that address.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	tick := time.NewTicker(Interval)
	defer tick.Stop()
	busy := &running{tenants: map[string]bool{}}
	defer busy.wait.Wait()
	for {
		tenants, err := s.NotifyingTenants(ctx)
		if err != nil && ctx.Err() == nil {
			log.Error("could not look for notifications", "error", err)
		}
		for _, t := range tenants {
			// One tenant with a slow receiver must not hold up the others.
			busy.start(t.Slug, func() {
				if err := sendAll(ctx, s, client, t); err != nil && ctx.Err() == nil {
					log.Error("could not send notifications", "tenant", t.Slug, "error", err)
				}
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.Changed():
		}
	}
}

// running makes sure that each tenant is worked on once at a time, and not too many together.
type running struct {
	mu      sync.Mutex
	tenants map[string]bool // true: look again when it is done
	wait    sync.WaitGroup
}

const maxTenants = 8

func (r *running) start(tenant string, work func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.tenants[tenant]; ok {
		r.tenants[tenant] = true
		return
	}
	if len(r.tenants) >= maxTenants {
		return // the next look finds it
	}
	r.tenants[tenant] = false
	r.wait.Go(func() {
		for {
			work()
			r.mu.Lock()
			if !r.tenants[tenant] {
				delete(r.tenants, tenant)
				r.mu.Unlock()
				return
			}
			r.tenants[tenant] = false
			r.mu.Unlock()
		}
	})
}

// sendAll sends what is waiting for a tenant, to all its webhooks at the same time.
func sendAll(ctx context.Context, s *store.Store, client *http.Client, t store.Tenant) error {
	for ctx.Err() == nil {
		list, err := s.TakeDeliveries(ctx, t)
		if err != nil || len(list) == 0 {
			return err
		}
		errs := make([]error, len(list))
		var wait sync.WaitGroup
		for i, d := range list {
			wait.Go(func() {
				problem := send(ctx, client, t.Slug, d)
				// The result must be saved even if the server is stopping.
				ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancel()
				if problem == "" {
					errs[i] = s.Delivered(ctx, t, d)
				} else {
					errs[i] = s.NotDelivered(ctx, t, d, problem)
				}
			})
		}
		wait.Wait()
		if err := errors.Join(errs...); err != nil {
			return err
		}
	}
	return nil
}

// send returns why the message did not arrive, or nothing. The text has nothing of the receiver's
// answer, which could contain anything.
func send(ctx context.Context, client *http.Client, tenant string, d store.Delivery) string {
	m := message{Type: "records.changed", Timestamp: time.Now().UTC(), Data: messageChange{Tenant: tenant, Webhook: d.Webhook}}
	for _, c := range d.Changes {
		m.Data.Changes = append(m.Data.Changes, change{c.Type, c.ID, strconv.FormatInt(c.Version, 10), c.Method == "DELETE", c.Time.UTC()})
	}
	body, err := json.Marshal(m)
	if err != nil {
		return "the message could not be written"
	}
	r, err := http.NewRequestWithContext(ctx, "POST", d.URL, bytes.NewReader(body))
	if err != nil {
		return "the address is not valid"
	}
	id, at := "msg_"+rand.Text(), strconv.FormatInt(m.Timestamp.Unix(), 10)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "OpenFMR")
	r.Header.Set("webhook-id", id)
	r.Header.Set("webhook-timestamp", at)
	r.Header.Set("webhook-signature", sign(d.Secret, id, at, body))
	res, err := client.Do(r)
	var timeout net.Error
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		return "the receiver did not answer in time"
	case err != nil:
		return "the receiver could not be reached"
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10)) // so that the connection can be used again
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Sprintf("the receiver answered with status %d", res.StatusCode)
	}
	return ""
}

func sign(secret []byte, id, at string, body []byte) string {
	h := hmac.New(sha256.New, secret)
	fmt.Fprintf(h, "%s.%s.", id, at)
	h.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(h.Sum(nil))
}
