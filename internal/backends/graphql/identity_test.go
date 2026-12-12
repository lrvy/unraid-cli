package graphql

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
)

func TestExistingOfficialKeyCannotBeIssued(t *testing.T) {
	const id = "ef4c295e-49cb-477e-b6db-a4dacf4d29fa"
	for _, tc := range []string{"concurrent-name", "stale-readback", "missing-readback"} {
		t.Run(tc, func(t *testing.T) {
			marker := ""
			writes := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Query     string
					Variables struct{ Input struct{ Description string } }
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil {
					t.Error("malformed GraphQL request")
					return
				}
				meta := map[string]any{"id": "host:" + id, "name": "Synthetic Key", "roles": []string{"GUEST"}, "permissions": []any{}, "createdAt": "2025-01-01"}
				data := map[string]any{}
				switch {
				case strings.Contains(req.Query, "AgentKeyList"):
					data["apiKeys"] = []any{}
				case strings.Contains(req.Query, "AgentKeyCreate"):
					writes++
					marker = req.Variables.Input.Description
					meta["description"] = marker
					if tc == "concurrent-name" {
						meta["description"] = "other issuer"
					}
					meta["key"] = strings.Repeat("a", 64)
					data["apiKey"] = map[string]any{"create": meta}
				case strings.Contains(req.Query, "query AgentKey("):
					meta["description"] = marker
					if tc == "stale-readback" {
						meta["roles"] = []string{"ADMIN"}
					}
					if tc != "missing-readback" {
						data["apiKey"] = meta
					}
				default:
					t.Error("unexpected GraphQL document")
				}
				json.NewEncoder(w).Encode(map[string]any{"data": data})
			}))
			defer server.Close()
			g := &GraphQLBackend{endpoint: server.URL, client: server.Client(), key: "synthetic", credentialOK: true}
			action, _ := catalog.Find("identity.apikeys", "create")
			in := catalog.M{"target": "Synthetic Key", "roles": []any{"GUEST"}, "permissions": []any{}}
			targets, err := action.Targets(in)
			if err != nil {
				t.Fatal(err)
			}
			out, err := g.ChangeKey(context.Background(), action, in)
			if err == nil || out.Secret != "" || writes != 0 {
				t.Fatal("unguarded mutation")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
			defer cancel()
			out, err = g.ChangeKey(adapters.WithGrant(ctx, action.ID, targets), action, in)
			if err == nil || out.Secret != "" || writes != 1 {
				t.Fatal("unverified secret disclosed")
			}
			var checkpoint KeyCheckpoint
			if !errors.As(err, &checkpoint) || checkpoint.Checkpoint == "" || strings.Contains(checkpoint.Error(), strings.Repeat("a", 64)) {
				t.Fatal("missing safe checkpoint")
			}
		})
	}
}

func TestOfficialKeyCreationWaitsForNativeIndex(t *testing.T) {
	const id = "ef4c295e-49cb-477e-b6db-a4dacf4d29fa"
	const name = "Guest Fixture"
	perm := []any{map[string]any{"resource": "INFO", "actions": []any{"READ_ANY"}}}
	createdAt := "2026-12-11T03:00:01.123Z"
	metadata := map[string]any{"id": "server:" + id, "name": name, "roles": []any{}, "permissions": perm, "createdAt": createdAt}
	var writes, reads int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string
			Variables struct{ Input struct{ Description string } }
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("malformed request")
			return
		}
		var data map[string]any
		switch {
		case strings.Contains(req.Query, "AgentKeyList"):
			data = map[string]any{"apiKeys": []any{}}
		case strings.Contains(req.Query, "AgentKeyCreate"):
			writes++
			metadata["description"] = req.Variables.Input.Description
			row := maps.Clone(metadata)
			row["key"] = strings.Repeat("b", 64)
			data = map[string]any{"apiKey": map[string]any{"create": row}}
		case strings.Contains(req.Query, "query AgentKey("):
			reads++
			switch reads {
			case 1:
				w.WriteHeader(403)
				return
			case 2:
				data = map[string]any{"apiKey": nil}
			default:
				data = map[string]any{"apiKey": metadata}
			}
		default:
			t.Error("unexpected document")
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer server.Close()
	g := &GraphQLBackend{endpoint: server.URL, client: server.Client(), key: "fixture", credentialOK: true}
	a, _ := catalog.Find("identity.apikeys", "create")
	in := catalog.M{"target": name, "roles": []any{}, "permissions": perm}
	targets, err := a.Targets(in)
	if err != nil {
		t.Fatal(err)
	}
	result, err := g.ChangeKey(adapters.WithGrant(t.Context(), a.ID, targets), a, in)
	if err != nil || result.ID != id || len(result.Secret) != 64 || reads != 3 || writes != 1 {
		t.Fatal("native key cache verification failed", err, reads, writes)
	}
}

func TestOfficialKeyDeleteRequiresStableAbsence(t *testing.T) {
	const id = "ef4c295e-49cb-477e-b6db-a4dacf4d29fa"
	key := map[string]any{"id": "server:" + id, "name": "Fixture", "roles": []string{}, "permissions": []Permission{{Resource: "INFO", Actions: []string{"READ_ANY"}}}, "createdAt": "2026-12-11T03:00:01.123Z"}
	reads, writes := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("malformed request")
			return
		}
		var data map[string]any
		switch {
		case strings.Contains(req.Query, "query AgentKey("):
			var observed any = key
			if writes != 0 {
				reads++
				if reads != 2 {
					observed = nil
				}
			}
			data = map[string]any{"apiKey": observed}
		case strings.Contains(req.Query, "AgentKeyDelete"):
			writes++
			data = map[string]any{"apiKey": map[string]any{"delete": true}}
		default:
			t.Error("unexpected document")
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer server.Close()
	g := &GraphQLBackend{endpoint: server.URL, client: server.Client(), key: "fixture", credentialOK: true}
	a, _ := catalog.Find("identity.apikeys", "delete")
	in := catalog.M{"target": id, "confirm": true}
	result, err := g.ChangeKey(adapters.WithGrant(t.Context(), a.ID, []string{"apikey:" + id}), a, in)
	if err != nil || result.ID != id || reads != 5 || writes != 1 {
		t.Fatal("premature deletion receipt", err, reads, writes)
	}
}
