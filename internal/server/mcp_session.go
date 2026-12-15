package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/config"
)

const (
	mcpSessionHeader = "Mcp-Session-Id"
	mcpIdleTimeout   = 15 * time.Minute
	mcpLifetime      = 8 * time.Hour
)

// A session binds a transport handle to a credential, never to cached grants.
// Both the handle and the bearer are stored only as SHA-256 digests.
type mcpSession struct {
	subject, bearerHash string
	lastSeen, expires   time.Time
	done                chan struct{}
	streaming           atomic.Bool
}

type mcpSessions struct {
	mu   sync.Mutex
	byID map[[32]byte]*mcpSession
}

func (s *mcpSession) expired(now time.Time) bool {
	return !now.Before(s.expires) || now.Sub(s.lastSeen) >= mcpIdleTimeout
}

func (ss *mcpSessions) dropLocked(key [32]byte) {
	close(ss.byID[key].done)
	delete(ss.byID, key)
}

func (ss *mcpSessions) create(sub auth.Subject, now time.Time) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := base64.RawURLEncoding.EncodeToString(raw[:])
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.byID == nil {
		ss.byID = make(map[[32]byte]*mcpSession)
	}
	for key, session := range ss.byID {
		if session.expired(now) || session.subject == sub.ID && session.bearerHash != sub.Token.Hash {
			ss.dropLocked(key)
		}
	}
	ss.byID[sha256.Sum256([]byte(id))] = &mcpSession{
		subject: sub.ID, bearerHash: sub.Token.Hash, lastSeen: now,
		expires: now.Add(mcpLifetime), done: make(chan struct{}),
	}
	return id, nil
}

// Failed authentication must evict revoked sessions, but someone who only
// knows a session ID must not be able to log its legitimate owner out.
func (ss *mcpSessions) invalidate(id string, state config.State) {
	key := sha256.Sum256([]byte(id))
	ss.mu.Lock()
	defer ss.mu.Unlock()
	session := ss.byID[key]
	if session == nil {
		return
	}
	for _, token := range state.Tokens {
		if token.ID == session.subject && token.Hash == session.bearerHash && token.Revoked == nil {
			return
		}
	}
	ss.dropLocked(key)
}

func (ss *mcpSessions) use(id string, sub auth.Subject, now time.Time, touch bool) (*mcpSession, int) {
	key := sha256.Sum256([]byte(id))
	ss.mu.Lock()
	defer ss.mu.Unlock()
	session := ss.byID[key]
	if session == nil || session.subject != sub.ID {
		return nil, http.StatusNotFound
	}
	if session.expired(now) {
		ss.dropLocked(key)
		return nil, http.StatusNotFound
	}
	if session.bearerHash != sub.Token.Hash {
		ss.dropLocked(key)
		return nil, http.StatusUnauthorized
	}
	if touch {
		session.lastSeen = now
	}
	return session, http.StatusOK
}

func (ss *mcpSessions) remove(id string) {
	key := sha256.Sum256([]byte(id))
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.byID[key] != nil {
		ss.dropLocked(key)
	}
}

type mcpSessionKey struct{}

func (s *Server) bindMCPSession(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	ids := r.Header.Values(mcpSessionHeader)
	if len(ids) == 0 && r.Method == http.MethodPost {
		// Only initialize can proceed without a session (checked after decoding).
		return r, true
	}
	if len(ids) != 1 || ids[0] == "" {
		fail(w, 400, "session", "one MCP session ID required")
		return nil, false
	}
	session, status := s.mcpSessions.use(ids[0], auth.From(r.Context()), s.Now(), true)
	if status != http.StatusOK {
		if status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", "Bearer")
		}
		fail(w, status, "session", "invalid MCP session")
		return nil, false
	}
	return r.WithContext(context.WithValue(r.Context(), mcpSessionKey{}, session)), true
}
