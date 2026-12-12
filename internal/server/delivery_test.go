package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
)

func TestA6Delivery(t *testing.T) {
	for _, tc := range []struct{ upstream, status string }{{"confirmed", "succeeded"}, {"denied", "failed"}} {
		t.Run(tc.upstream, func(t *testing.T) {
			f := setupDomains(t)
			var disposition atomic.Value
			disposition.Store("pending")
			var queries atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				queries.Add(1)
				if r.Method != "GET" || !strings.HasPrefix(r.URL.Path, "/receipts/") || r.Header.Get("Authorization") != "" {
					t.Error("invalid recipient status request")
				}
				ref := path.Base(r.URL.Path)
				status := disposition.Load().(string)
				switch status {
				case "mismatch":
					status, ref = "confirmed", "unrelated"
				case "redirect":
					http.Redirect(w, r, "/invalid", http.StatusSeeOther)
					return
				case "conflicting_status":
					_, _ = fmt.Fprintf(w, `{"ref":%q,"status":"pending","Status":"confirmed"}`, ref)
					return
				case "conflicting_ref":
					_, _ = fmt.Fprintf(w, `{"ref":"other-event","ref":%q,"status":"confirmed"}`, ref)
					return
				case "oversized":
					_, _ = w.Write([]byte(strings.Repeat(" ", 5000)))
				}
				_ = json.NewEncoder(w).Encode(M{"ref": ref, "status": status})
			}))
			defer provider.Close()
			f.state.NotificationReceiptURL = provider.URL + "/receipts"
			f.save()
			const id = "system.notifications.send"
			in := M{"message": "Hello"}
			chosen := f.domainPlan(id, in)
			receipt := f.domainApply(id, in, chosen, "notification")
			if receipt["status"] != "pending" || queries.Load() != 0 {
				t.Fatal("notifier acceptance reported as delivery")
			}
			f.restart()
			lookup := "/runs/by-request/notification"
			check(t, f.req("GET", "/runs/"+receipt["id"].(string), f.reader, "", nil), 403)
			if queries.Load() != 0 {
				t.Fatal("unauthorized lookup contacted the recipient")
			}
			ambiguous := []string{"pending", "mismatch", "redirect", "oversized", "unsupported", "conflicting_status", "conflicting_ref"}
			for _, status := range ambiguous {
				disposition.Store(status)
				observed := check(t, f.req("GET", lookup, f.admin, "", nil), 200)
				if !reflect.DeepEqual(receipt, observed) {
					t.Fatalf("changed receipt on %s", status)
				}
			}
			old := f.state.NotificationReceiptURL
			f.state.NotificationReceiptURL += "/replacement"
			f.save()
			if got := check(t, f.req("GET", lookup, f.admin, "", nil), 200); !reflect.DeepEqual(receipt, got) || queries.Load() != int32(len(ambiguous)) {
				t.Fatal("replacement recipient verified old event")
			}
			f.state.NotificationReceiptURL = old
			f.save()
			disposition.Store(tc.upstream)
			result := f.domainApply(id, in, chosen, "notification")
			ev := result["results"].([]any)[0].(M)["evidence"].(M)
			if result["status"] != tc.status || ev["delivery"] != tc.upstream || result["id"] != receipt["id"] {
				t.Fatal("missing correlated recipient attestation")
			}
			if got := check(t, f.req("GET", lookup, f.admin, "", nil), 200); !reflect.DeepEqual(result, got) || queries.Load() != int32(len(ambiguous)+1) || f.model.Calls["send"] != 1 {
				t.Fatal("terminal receipt was refetched or redispatched")
			}
		})
	}
}

type delayedNotifier struct {
	adapters.System
	event   chan string
	release chan struct{}
}

func (d delayedNotifier) Send(_ context.Context, event, msg string) (adapters.Reference, error) {
	d.event <- event
	<-d.release
	return adapters.Reference{}, errors.New("notifier acknowledgement lost")
}

func TestA6LostNotifierAcknowledgement(t *testing.T) {
	f := setupDomains(t)
	var delivered atomic.Value
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref := path.Base(r.URL.Path)
		if ref != delivered.Load() {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(M{"ref": ref, "status": "confirmed"})
	}))
	defer provider.Close()
	f.state.NotificationReceiptURL = provider.URL
	f.save()
	const id = "system.notifications.send"
	in := M{"message": "Hello"}
	p := f.domainPlan(id, in)
	d := delayedNotifier{f.s.System, make(chan string, 1), make(chan struct{})}
	f.s.System = d
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		_, path := paths(id)
		done <- f.req("POST", path, f.admin, "delayed", M{"plan": p, "input": in})
	}()
	event := <-d.event
	receipt := check(t, f.req("GET", "/runs/by-request/delayed", f.admin, "", nil), 200)
	// Release before assertions so a regression never strands the test worker.
	close(d.release)
	ambiguous := check(t, <-done, 200)
	ev := receipt["results"].([]any)[0].(M)["evidence"].(M)
	if receipt["status"] != "pending" || ev["ref"] != event || ev["delivery"] != "unconfirmed" || ambiguous["status"] != "unknown" {
		t.Fatal("correlation key was not durable before dispatch")
	}
	delivered.Store(event)
	f.restart()
	result := check(t, f.req("GET", "/runs/by-request/delayed", f.admin, "", nil), 200)
	if result["status"] != "succeeded" || result["id"] != receipt["id"] {
		t.Fatal("recipient could not confirm lost native acknowledgement")
	}
}
