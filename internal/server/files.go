package server

import (
	"errors"
	"github.com/lrvy/unraid-cli/internal/artifacts"
	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

func validScope(a catalog.Action, t string) bool {
	return a.ValidScope(t)
}
func scope(w http.ResponseWriter, r *http.Request, action, target string) bool {
	a, ok := actionID(action)
	if !ok || !validScope(a, target) {
		invalid(w)
		return false
	}
	if !permitted(auth.From(r.Context()), a, []string{target}) {
		denied(w)
		return false
	}
	return true
}

// Keep stream failures distinct from filesystem failures during publication.
var errUploadBody = errors.New("upload too large or incomplete")

type uploadReader struct{ io.Reader }

func (r uploadReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil && err != io.EOF {
		return n, errUploadBody
	}
	return n, err
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	action, target := r.Header.Get("X-Action"), r.Header.Get("X-Target")
	if action == "" || target == "" {
		invalid(w)
		return
	}
	if !scope(w, r, action, target) {
		return
	}
	name := r.Header.Get("X-Filename")
	r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
	var reader io.Reader = r.Body
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		mr, e := r.MultipartReader()
		if e != nil {
			invalid(w)
			return
		}
		p, e := mr.NextPart()
		if e != nil {
			invalid(w)
			return
		}
		defer p.Close()
		reader = p
		name = p.FileName()
	}
	if name == "" || len(name) > 255 || name != filepath.Base(name) || name == "." || name == ".." || !validUploadName(name) {
		invalid(w)
		return
	}
	now := s.Now()
	m := artifacts.Meta{ID: disk.ID(), Owner: auth.From(r.Context()).ID, Filename: name, Action: action, Target: target, Expires: now.Add(time.Hour)}
	if err := s.artifacts.PutReader(m, uploadReader{reader}, now); err != nil {
		switch {
		case errors.Is(err, artifacts.ErrLimit):
			artifactLimit(w)
		case errors.Is(err, errUploadBody):
			fail(w, 413, "body_limit", errUploadBody.Error())
		default:
			internal(w)
		}
		return
	}
	reply(w, 200, m)
}

// validUploadName rejects control characters and invalid UTF-8: the name is
// stored as metadata and replayed into Content-Disposition on download.
func validUploadName(name string) bool {
	if !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func artifactLimit(w http.ResponseWriter) {
	fail(w, 413, "size_limit", "artifact storage limit reached")
}

func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	m, e := s.artifacts.Get(id)
	if errors.Is(e, os.ErrNotExist) {
		s.serveFlashBytes(w, r)
		return
	}
	if e != nil {
		lookupError(w, e)
		return
	}
	if m.Owner != auth.From(r.Context()).ID {
		denied(w)
		return
	}
	if !scope(w, r, m.Action, m.Target) {
		return
	}
	if now := s.Now(); !now.Before(m.Expires) {
		if err := s.artifacts.RemoveExpired(id, now); err != nil {
			internal(w)
			return
		}
		fail(w, 410, "expired", "artifact expired")
		return
	}
	f, e := os.OpenFile(s.artifacts.BytesPath(id), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if e != nil {
		lookupError(w, e)
		return
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() {
		internal(w)
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": m.Filename}))
	_, _ = io.Copy(w, f)
}

// Credentials are ephemeral: never serialized to disk, logs or run evidence.
type credential struct {
	owner, action, target, kind, secret string
	expires                             time.Time
}
type vaultEntry struct {
	credential
	timer *time.Timer
}
type vault struct {
	mu    sync.Mutex
	items map[string]vaultEntry
}

func (v *vault) put(c credential, now time.Time) (string, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.items == nil {
		v.items = make(map[string]vaultEntry)
	}
	for ref, entry := range v.items {
		if !now.Before(entry.expires) {
			v.removeLocked(ref)
		}
	}
	perOwner := 0
	for _, entry := range v.items {
		if entry.owner == c.owner {
			perOwner++
		}
	}
	if perOwner >= maxCredentialsPerOwner || len(v.items) >= maxCredentialsTotal {
		return "", false
	}
	id := disk.ID()
	// Capture only the opaque reference, not the secret, in the callback.
	timer := time.AfterFunc(c.expires.Sub(now), func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		delete(v.items, id)
	})
	v.items[id] = vaultEntry{c, timer}
	return id, true
}

const (
	maxSecretBytes         = 64 << 10
	maxCredentialsPerOwner = 32
	maxCredentialsTotal    = 256
)

// The caller holds mu and has verified that ref exists.
func (v *vault) removeLocked(ref string) {
	v.items[ref].timer.Stop()
	delete(v.items, ref)
}

func (v *vault) clear() {
	v.mu.Lock()
	defer v.mu.Unlock()
	for ref := range v.items {
		v.removeLocked(ref)
	}
}

func (c credential) matches(owner, action, target string, now time.Time) bool {
	return c.owner == owner && c.action == action && c.target == target &&
		c.kind == catalog.CredentialKindFor(action) && now.Before(c.expires)
}

func (v *vault) take(ref, owner, action, target string, now time.Time) (string, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	c, ok := v.items[ref]
	if !ok || !c.matches(owner, action, target, now) {
		return "", false
	}
	v.removeLocked(ref)
	return c.secret, true
}
func (s *Server) credentials(w http.ResponseWriter, r *http.Request) {
	var in M
	if !decode(w, r, &in) {
		return
	}
	if !catalog.CredentialInput.Valid(in) {
		invalid(w)
		return
	}
	action, target := in["action"].(string), in["target"].(string)
	if !scope(w, r, action, target) {
		return
	}
	secret, ok := in["secret"].(string)
	if !ok {
		secret = in["value"].(string)
	}
	if len(secret) == 0 || len(secret) > maxSecretBytes {
		invalid(w)
		return
	}
	kind, _ := in["kind"].(string)
	if kind == "" {
		kind = catalog.CredentialKindFor(action)
	}
	now := s.Now()
	ref, ok := s.vault.put(credential{owner: auth.From(r.Context()).ID, action: action, target: target, kind: kind, secret: secret, expires: now.Add(5 * time.Minute)}, now)
	if !ok {
		fail(w, 413, "size_limit", "credential store limit reached")
		return
	}
	reply(w, 200, M{"ref": ref})
}
