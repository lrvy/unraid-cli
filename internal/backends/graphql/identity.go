package graphql

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

const (
	keyList            = "identity.apikeys.list"
	keyCreate          = "identity.apikeys.create"
	keyUpdate          = "identity.apikeys.update"
	keyDelete          = "identity.apikeys.delete"
	onboardingComplete = "identity.onboarding.complete"
	keyFields          = "id name roles permissions { resource actions }"
	keyListQuery       = "query AgentKeyList { apiKeys { " + keyFields + " } }"
	keyQuery           = "query AgentKey($id:PrefixedID!) { apiKey(id:$id) { " + keyFields + " description createdAt } }"
	keyCreateMutation  = "mutation AgentKeyCreate($input:CreateApiKeyInput!) { apiKey { create(input:$input) { " + keyFields + " description createdAt key } } }"
	keyUpdateMutation  = "mutation AgentKeyUpdate($input:UpdateApiKeyInput!) { apiKey { update(input:$input) { id } } }"
	keyDeleteMutation  = "mutation AgentKeyDelete($input:DeleteApiKeyInput!) { apiKey { delete(input:$input) } }"
)

func IdentityAction(id string) bool {
	if SSOAction(id) {
		return true
	}
	switch id {
	case keyList, keyCreate, keyUpdate, keyDelete, onboardingComplete:
		return true
	}
	return false
}

type Permission struct {
	Resource string   `json:"resource"`
	Actions  []string `json:"actions"`
}
type KeyMetadata struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Roles       []string     `json:"roles"`
	Permissions []Permission `json:"permissions"`
}
type keyDetails struct {
	KeyMetadata
	Description string `json:"description"`
	CreatedAt   string `json:"createdAt"`
}

func normalizeKey(k *KeyMetadata) bool {
	// The official PrefixedID scalar adds the server's ID on output. This
	// agent has a single configured endpoint and authorizes the bare UUID.
	if _, id, ok := strings.Cut(k.ID, ":"); ok {
		k.ID = id
	}
	if !(catalog.Action{Target: "apikey"}).ValidScope("apikey:"+k.ID) || k.Name == "" || k.Roles == nil || k.Permissions == nil {
		return false
	}
	slices.Sort(k.Roles)
	slices.SortFunc(k.Permissions, func(a, b Permission) int { return strings.Compare(a.Resource, b.Resource) })
	for _, p := range k.Permissions {
		if p.Resource == "" || len(p.Actions) == 0 {
			return false
		}
		slices.Sort(p.Actions)
	}
	return true
}
func (g *GraphQLBackend) findKey(ctx context.Context, id string) (*keyDetails, error) {
	if g.key == "" {
		return nil, unavailable
	}
	var result map[string]json.RawMessage
	status, err := g.queryVariables(ctx, keyQuery, map[string]any{"id": id}, &result)
	raw, ok := result["apiKey"]
	if err != nil || !ok {
		return nil, KeyCheckpoint{"lookup_response", status}
	}
	if string(raw) == "null" {
		return nil, nil
	}
	var k keyDetails
	if json.Unmarshal(raw, &k) != nil || !normalizeKey(&k.KeyMetadata) || k.ID != id || k.CreatedAt == "" {
		return nil, KeyCheckpoint{"lookup_metadata", status}
	}
	return &k, nil
}
func (g *GraphQLBackend) Keys(ctx context.Context, id string) (adapters.List[KeyMetadata], error) {
	out := adapters.List[KeyMetadata]{Items: []KeyMetadata{}}
	if id != "" {
		k, err := g.findKey(ctx, id)
		if err != nil || k == nil {
			return out, unavailable
		}
		out.Items = append(out.Items, k.KeyMetadata)
		return out, nil
	}
	if g.key == "" {
		return out, unavailable
	}
	var data struct {
		Keys []KeyMetadata `json:"apiKeys"`
	}
	_, err := g.query(ctx, keyListQuery, &data)
	if err != nil || data.Keys == nil {
		return out, unavailable
	}
	seen := map[string]bool{}
	for i := range data.Keys {
		if !normalizeKey(&data.Keys[i]) || seen[data.Keys[i].ID] {
			return out, unavailable
		}
		seen[data.Keys[i].ID] = true
	}
	return adapters.List[KeyMetadata]{Items: data.Keys}, nil
}

// A plan cannot migrate to a new agent process or another configured official
// endpoint, even when both report the same schema version and absent name.
var identityPlanKey = func() []byte { k := make([]byte, 32); rand.Read(k); return k }()

func (g *GraphQLBackend) identityBinding(data []byte) string {
	h := hmac.New(sha256.New, identityPlanKey)
	h.Write([]byte(g.endpoint))
	h.Write([]byte{0})
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}
func (g *GraphQLBackend) KeyVersion(ctx context.Context, action, id string) (string, error) {
	if action == keyCreate {
		keys, err := g.Keys(ctx, "")
		if err != nil {
			return "", err
		}
		for _, key := range keys.Items {
			if key.Name == id {
				return "", unavailable
			}
		}
		return g.identityBinding([]byte("absent:" + id)), nil
	}
	k, err := g.findKey(ctx, id)
	if err != nil || k == nil {
		return "", unavailable
	}
	b, err := json.Marshal(k)
	if err != nil {
		return "", unavailable
	}
	return g.identityBinding(b), nil
}

var keySecret = regexp.MustCompile(`^[0-9a-f]{64}$`)

type NewKey struct{ ID, Secret string }

// KeyCheckpoint contains only local stage identifiers and the HTTP status.
// Never attach an upstream payload or error message to the public receipt.
type KeyCheckpoint struct {
	Checkpoint string `json:"checkpoint"`
	HTTPStatus int    `json:"http_status"`
}

func (d KeyCheckpoint) Error() string { return d.Checkpoint }

// Native persistence and permission synchronization can take longer than the
// discovery probe. Dispatch a write once, allowing its reply to finish.
func (g *GraphQLBackend) keyMutation(ctx context.Context, doc string, input any, out any) (int, error) {
	backend := *g
	client := *g.client
	client.Timeout = 30 * time.Second
	backend.client = &client
	return backend.queryVariables(ctx, doc, map[string]any{"input": input}, out)
}

// The official filesystem watcher temporarily empties its in-memory key
// index before loading all keys from disk. Poll only the named read after a
// confirmed mutation, under the same official credential and local deadline.
func (g *GraphQLBackend) confirmKey(ctx context.Context, id string, requiredReads int, check func(*keyDetails) (bool, KeyCheckpoint)) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	matched := 0
	for {
		k, err := g.findKey(ctx, id)
		var reason KeyCheckpoint
		if err != nil {
			matched = 0
			if !errors.As(err, &reason) {
				return err
			}
			if reason.Checkpoint == "lookup_metadata" {
				return reason
			}
		} else {
			ok, failure := check(k)
			if ok {
				matched++
				if matched == requiredReads {
					return nil
				}
				reason = KeyCheckpoint{"lookup_stability", 200}
			} else {
				matched = 0
				reason = failure
			}
			if reason.Checkpoint == "lookup_identity" {
				return reason
			}
		}
		select {
		case <-ctx.Done():
			return reason
		case <-ticker.C:
		}
	}
}
func (g *GraphQLBackend) ChangeKey(ctx context.Context, a catalog.Action, input catalog.M) (NewKey, error) {
	var empty NewKey
	keys, err := a.Targets(input)
	if err != nil || adapters.CheckIdentityGrant(ctx, a.ID, keys) != nil || g.key == "" {
		return empty, adapters.ErrNotApplied
	}
	id := input["target"].(string)
	if _, err := g.KeyVersion(ctx, a.ID, id); err != nil {
		return empty, adapters.ErrNotApplied
	}
	if a.ID == keyDelete {
		var data struct {
			Key struct {
				Deleted bool `json:"delete"`
			} `json:"apiKey"`
		}
		status, err := g.keyMutation(ctx, keyDeleteMutation, map[string]any{"ids": []string{id}}, &data)
		if err != nil || !data.Key.Deleted {
			return empty, KeyCheckpoint{"mutation_response", status}
		}
		// A single absent lookup can occur during an in-progress watcher reload.
		if err = g.confirmKey(ctx, id, 3, func(k *keyDetails) (bool, KeyCheckpoint) { return k == nil, KeyCheckpoint{"lookup_present", 200} }); err != nil {
			return empty, err
		}
		return NewKey{ID: id}, nil
	}
	if a.ID != keyUpdate && a.ID != keyCreate {
		return empty, adapters.ErrNotApplied
	}
	want := KeyMetadata{ID: id, Name: id, Roles: []string{}, Permissions: []Permission{}}
	b, _ := json.Marshal(input)
	if json.Unmarshal(b, &want) != nil {
		return empty, adapters.ErrNotApplied
	}
	args := maps.Clone(input)
	delete(args, "target")
	var result NewKey
	var marker string
	if a.ID == keyCreate {
		marker = "unraid-cli " + disk.ID()
		args["name"], args["description"], args["overwrite"] = id, marker, false
		var data struct {
			Key struct {
				Created struct {
					keyDetails
					Secret string `json:"key"`
				} `json:"create"`
			} `json:"apiKey"`
		}
		status, err := g.keyMutation(ctx, keyCreateMutation, args, &data)
		k := data.Key.Created
		// On a name conflict the native service may return an existing key,
		// including its secret. Only a key marked by this request can be issued.
		switch {
		case err != nil:
			return empty, KeyCheckpoint{"mutation_response", status}
		case !normalizeKey(&k.KeyMetadata):
			return empty, KeyCheckpoint{"mutation_metadata", status}
		case k.Description != marker || k.Name != id:
			return empty, KeyCheckpoint{"mutation_identity", status}
		case !keySecret.MatchString(k.Secret):
			return empty, KeyCheckpoint{"mutation_credential", status}
		}
		result = NewKey{ID: k.ID, Secret: k.Secret}
	} else {
		args["id"] = id
		var data struct {
			Key struct {
				Updated struct {
					ID string `json:"id"`
				} `json:"update"`
			} `json:"apiKey"`
		}
		status, err := g.keyMutation(ctx, keyUpdateMutation, args, &data)
		got := data.Key.Updated.ID
		if _, bare, ok := strings.Cut(got, ":"); ok {
			got = bare
		}
		if err != nil || got != id {
			return empty, KeyCheckpoint{"mutation_response", status}
		}
		result.ID = id
	}
	err = g.confirmKey(ctx, result.ID, 1, func(actual *keyDetails) (bool, KeyCheckpoint) {
		if actual == nil {
			return false, KeyCheckpoint{"lookup_missing", 200}
		}
		if marker != "" && (actual.Description != marker || actual.Name != id) {
			return false, KeyCheckpoint{"lookup_identity", 200}
		}
		want.ID, want.Name = result.ID, actual.Name
		if !normalizeKey(&want) || !reflect.DeepEqual(want, actual.KeyMetadata) {
			return false, KeyCheckpoint{"lookup_grants", 200}
		}
		return true, KeyCheckpoint{}
	})
	if err != nil {
		return empty, err
	}
	return result, nil
}
