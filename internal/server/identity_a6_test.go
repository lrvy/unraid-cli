package server

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

// These are decisions of the private test identity provider. The fixture
// issues no authorization codes, bearer tokens or Unraid sessions.
type a6ConsentAttempt struct {
	ref     string
	started bool
	status  string
}

func TestA6IdentityConsentHasNoUnraidLoginReceipt(t *testing.T) {
	const clientID = "a6-private-client"
	const callback = "https://127.0.0.1/graphql/api/auth/oidc/callback"
	operator := rand.Text()
	attempts := map[string]*a6ConsentAttempt{}
	receipts := map[string]*a6ConsentAttempt{}
	var mu sync.Mutex
	idp := httptest.NewUnstartedServer(nil)
	origin := "https://" + idp.Listener.Addr().String()
	idp.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		switch {
		case r.Method == "GET" && r.URL.Path == "/.well-known/openid-configuration":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(M{
				"issuer": origin, "authorization_endpoint": origin + "/authorize",
				"token_endpoint": origin + "/token", "jwks_uri": origin + "/jwks",
				"response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"},
				"id_token_signing_alg_values_supported": []string{"RS256"},
			})
		case r.Method == "GET" && r.URL.Path == "/authorize":
			q := r.URL.Query()
			a := attempts[q.Get("state")]
			if a == nil || a.started || len(q) != 5 || q.Get("scope") != "openid profile email" || q.Get("client_id") != clientID || q.Get("response_type") != "code" || q.Get("redirect_uri") != callback {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			a.started = true
			w.WriteHeader(http.StatusOK)
		case r.Method == "POST" && r.URL.Path == "/fixture/decision":
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+operator)) != 1 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			var in struct{ Ref, Status string }
			if json.NewDecoder(r.Body).Decode(&in) != nil || (in.Status != "denied" && in.Status != "confirmed") {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			a := receipts[in.Ref]
			if a == nil || !a.started {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if a.status != "pending" {
				w.WriteHeader(http.StatusConflict)
				return
			}
			a.status = in.Status
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/fixture/receipts/"):
			ref := strings.TrimPrefix(r.URL.Path, "/fixture/receipts/")
			a := receipts[ref]
			if a == nil || !a.started {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"ref": a.ref, "consent": a.status})
		default:
			http.NotFound(w, r)
		}
	})
	idp.StartTLS()
	defer idp.Close()
	client := idp.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	request := func(method, path, body, key string, status int, out any) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, idp.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal("cannot build private fixture request")
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal("private fixture connection failed")
		}
		defer res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("unexpected fixture HTTP status %d", res.StatusCode)
		}
		if out != nil && json.NewDecoder(res.Body).Decode(out) != nil {
			t.Fatal("invalid fixture evidence")
		}
	}
	var discovered struct {
		Issuer    string `json:"issuer"`
		Authorize string `json:"authorization_endpoint"`
	}
	request("GET", "/.well-known/openid-configuration", "", "", 200, &discovered)
	if discovered.Issuer != idp.URL || discovered.Authorize != idp.URL+"/authorize" {
		t.Fatal("private issuer metadata mismatch")
	}
	authorizePath := strings.TrimPrefix(discovered.Authorize, idp.URL)

	f := setupSSO(t, catalog.SSOProviderUpdate)
	f.mu.Lock()
	synthetic := f.doc["providers"].([]any)[1].(M)
	synthetic["issuer"], synthetic["clientId"] = idp.URL, clientID
	f.persist()
	f.mu.Unlock()
	f.state.Tokens[0].Targets = []string{"oidc:secondary", "oidc_config:all", "oidc_subject:" + fixtureSubject}
	f.save()
	const action = catalog.SSOProviderUpdate
	configID := disk.ID()
	in := M{"target": "secondary", "allow_subject": fixtureSubject}
	config := f.domainApply(action, in, f.domainPlan(action, in), configID)
	if config["action"] != action || config["status"] != "succeeded" {
		t.Fatal("fixture provider configuration was not confirmed")
	}
	results, ok := config["results"].([]any)
	if !ok || len(results) != 3 {
		t.Fatal("missing configuration result for a required scope")
	}
	for _, result := range results {
		row := result.(M)
		if !reflect.DeepEqual(row["evidence"], M{"ref": "oidc:secondary:configuration-verified"}) {
			t.Fatal("expected only configuration evidence")
		}
	}

	var refs []string
	for _, status := range []string{"pending", "denied", "confirmed"} {
		// The state is a synthetic public flow label for the consent fixture.
		// It cannot authenticate a session and is never sent to a real IdP.
		state, ref := disk.ID(), disk.ID()
		mu.Lock()
		a := &a6ConsentAttempt{ref: ref, status: "pending"}
		attempts[state], receipts[ref] = a, a
		mu.Unlock()
		refs = append(refs, ref)
		request("GET", "/fixture/receipts/"+ref, "", "", 404, nil)
		q := url.Values{"response_type": {"code"}, "scope": {"openid profile email"}, "client_id": {clientID}, "redirect_uri": {callback}, "state": {state}}
		request("GET", authorizePath+"?"+q.Encode(), "", "", 200, nil)
		if status != "pending" {
			body, _ := json.Marshal(map[string]string{"ref": ref, "status": status})
			request("POST", "/fixture/decision", string(body), "", 403, nil)
			request("POST", "/fixture/decision", string(body), operator, 204, nil)
			request("POST", "/fixture/decision", string(body), operator, 409, nil)
		}
	}
	for i, status := range []string{"pending", "denied", "confirmed"} {
		ref := refs[i]
		var actual map[string]string
		request("GET", "/fixture/receipts/"+ref, "", "", 200, &actual)
		if !reflect.DeepEqual(actual, map[string]string{"ref": ref, "consent": status}) {
			t.Fatal("private IdP decision mismatch")
		}
		// No official interface binds the IdP's decision receipt to an Agent
		// login run. Even a confirmed decision must not verify an Unraid login.
		check(t, f.req("GET", "/runs/by-request/"+ref, f.admin, "", nil), 404)
		got := check(t, f.req("GET", "/runs/by-request/"+configID, f.admin, "", nil), 200)
		if !reflect.DeepEqual(got, config) {
			t.Fatal("an independent consent decision changed the configuration receipt")
		}
	}
}
