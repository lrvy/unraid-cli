package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/backends/graphql"
	"github.com/lrvy/unraid-cli/internal/disk"
)

func (s *Server) identityGraph(ctx context.Context, op operation) (*graphql.GraphQLBackend, error) {
	b, _, e := s.selectBackend(op.a, s.registry.Snapshot(ctx))
	if e != nil {
		return nil, e
	}
	g, ok := b.(*graphql.GraphQLBackend)
	if !ok {
		return nil, errors.New("official API unavailable")
	}
	return g, nil
}
func (s *Server) graphIdentityVersion(ctx context.Context, op operation, key string) (string, error) {
	g, e := s.identityGraph(ctx, op)
	if e != nil {
		return "", e
	}
	if op.a.ID == "identity.onboarding.complete" {
		return g.OnboardingVersion(ctx, s.Identity)
	}
	if key != op.targets[0] {
		// Delegated grants are fixed official schema enum values. The primary
		// resource version and the pinned official API version cover mutation.
		return "graphql:grant:" + key, nil
	}
	return g.KeyVersion(ctx, op.a.ID, op.input["target"].(string))
}
func (s *Server) changeGraphIdentity(ctx context.Context, op operation) (adapters.Reference, error) {
	g, e := s.identityGraph(ctx, op)
	if e != nil {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	if op.a.ID == "identity.onboarding.complete" {
		return g.CompleteOnboarding(ctx, s.Identity)
	}
	result, e := g.ChangeKey(ctx, op.a, op.input)
	if e != nil {
		return adapters.Reference{}, e
	}
	if op.a.ID != "identity.apikeys.create" {
		return adapters.Reference{Ref: "apikey:" + result.ID}, nil
	}
	now := s.Now()
	expires := now.Add(s.TTL)
	ref := s.issued.put(issuedKey{op.sub.ID, slices.Clone(op.targets), result.Secret, expires}, now)
	if ref == "" {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	return adapters.Reference{Ref: ref, ExpiresAt: &expires, KeyID: result.ID}, nil
}

type issuedKey struct {
	owner   string
	targets []string
	secret  string
	expires time.Time
}
type issuedKeyStore struct {
	mu      sync.Mutex
	entries map[string]issuedKey
}

func (k *issuedKeyStore) put(item issuedKey, now time.Time) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.entries == nil {
		k.entries = map[string]issuedKey{}
	}
	for id, entry := range k.entries {
		if !now.Before(entry.expires) {
			delete(k.entries, id)
		}
	}
	if len(k.entries) >= maxIssuedKeys {
		return ""
	}
	id := disk.ID()
	k.entries[id] = item
	return id
}

// sweep drops expired entries; claimIssuedKey calls it too so an unclaimed key
// can't stay in memory past its TTL without a timer per entry.
func (k *issuedKeyStore) sweep(now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for id, entry := range k.entries {
		if !now.Before(entry.expires) {
			delete(k.entries, id)
		}
	}
}

const maxIssuedKeys = 64

func (s *Server) claimIssuedKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Target string `json:"target"`
	}
	if !decode(w, r, &in) {
		return
	}
	const action = "identity.apikeys.create"
	if !scope(w, r, action, in.Target) {
		return
	}
	sub := auth.From(r.Context())
	a, _ := actionID(action)
	ref := r.PathValue("ref")
	s.issued.mu.Lock()
	defer s.issued.mu.Unlock()
	k, ok := s.issued.entries[ref]
	if !ok || k.owner != sub.ID || len(k.targets) == 0 || k.targets[0] != in.Target || !permitted(sub, a, k.targets) {
		fail(w, 404, "not_found", "issued key unavailable")
		return
	}
	delete(s.issued.entries, ref)
	if !s.Now().Before(k.expires) {
		fail(w, 410, "expired", "issued key expired")
		return
	}
	reply(w, 200, M{"key": k.secret})
}
