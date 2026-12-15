package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"github.com/lrvy/unraid-cli/internal/config"
	"net/http"
	"strings"
)

type Subject struct {
	ID    string
	Token config.Token
	State config.State
}
type key struct{}

func Authenticate(r *http.Request, s config.State) (context.Context, bool) {
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		return nil, false
	}
	f := strings.Fields(headers[0])
	if len(f) != 2 || !strings.EqualFold(f[0], "Bearer") {
		return nil, false
	}
	h := sha256.Sum256([]byte(f[1]))
	for _, t := range s.Tokens {
		b, _ := hex.DecodeString(t.Hash)
		if subtle.ConstantTimeCompare(b, h[:]) == 1 && t.Revoked == nil {
			// Expand once on the request-local copy, not for every action in
			// discovery. Leave persisted state and its fingerprint untouched.
			if t.Groups != nil {
				t.Grants, t.Groups = t.EffectiveGrants(), nil
			}
			return context.WithValue(r.Context(), key{}, Subject{t.ID, t, s}), true
		}
	}
	return nil, false
}
func From(ctx context.Context) Subject { return ctx.Value(key{}).(Subject) }
