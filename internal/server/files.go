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
	"time"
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
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	action, target := r.Header.Get("X-Action"), r.Header.Get("X-Target")
	if action == "" {
		action = "system.info.get"
	}
	if target == "" {
		target = "host"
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
	if name == "" || len(name) > 255 || name != filepath.Base(name) || name == "." || name == ".." {
		invalid(w)
		return
	}
	b, e := io.ReadAll(reader)
	if e != nil {
		fail(w, 413, "body_limit", "upload too large or incomplete")
		return
	}
	m := artifacts.Meta{ID: disk.ID(), Owner: auth.From(r.Context()).ID, Filename: name, Action: action, Target: target, Expires: s.Now().Add(time.Hour)}
	if s.artifacts.Put(m, b) != nil {
		internal(w)
		return
	}
	reply(w, 200, m)
}
func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	m, e := s.artifacts.Get(r.PathValue("id"))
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
	if !s.Now().Before(m.Expires) {
		fail(w, 410, "expired", "artifact expired")
		return
	}
	f, e := os.Open(s.artifacts.BytesPath(m.ID))
	if e != nil {
		internal(w)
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
	owner, action, target, secret string
	expires                       time.Time
}
type vault struct {
	mu    sync.Mutex
	items map[string]credential
}

func (v *vault) put(c credential, now time.Time) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.items == nil {
		v.items = map[string]credential{}
	}
	for k, x := range v.items {
		if !now.Before(x.expires) {
			delete(v.items, k)
		}
	}
	id := disk.ID()
	v.items[id] = c
	return id
}
func (v *vault) take(ref, owner, action, target string, now time.Time) (string, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	c, ok := v.items[ref]
	if !ok || owner != c.owner || action != c.action || target != c.target || !now.Before(c.expires) {
		return "", false
	}
	delete(v.items, ref)
	return c.secret, true
}
func (s *Server) credentials(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind   string `json:"kind"`
		Secret string `json:"secret"`
		Value  string `json:"value"`
		Action string `json:"action"`
		Target string `json:"target"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Value != "" {
		if in.Secret != "" {
			invalid(w)
			return
		}
		in.Secret = in.Value
	}
	if in.Secret == "" {
		invalid(w)
		return
	}
	// The kind documents what the caller is storing so the server and the
	// consuming action can validate it before use. Empty keeps the historical
	// behaviour for one release.
	switch in.Kind {
	case "", "text", "password", "license_key", "json":
	default:
		invalid(w)
		return
	}
	if !scope(w, r, in.Action, in.Target) {
		return
	}
	sub := auth.From(r.Context())
	ref := s.vault.put(credential{sub.ID, in.Action, in.Target, in.Secret, s.Now().Add(5 * time.Minute)}, s.Now())
	reply(w, 200, M{"ref": ref})
}
