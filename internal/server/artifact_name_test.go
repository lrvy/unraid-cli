package server

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"
)

// Upload names land in metadata and are replayed into Content-Disposition, so
// control characters and invalid UTF-8 must be rejected at intake.
func TestUploadRejectsControlAndInvalidUTF8Filename(t *testing.T) {
	f := setup(t)
	for _, name := range []string{"bad\x00name.bin", "bad\nname.bin", "bad\x7f.bin", "\xff\xfe.bin"} {
		r := httptest.NewRequest("POST", base+"/artifacts", strings.NewReader("ok"))
		r.Header.Set("Authorization", "Bearer "+f.admin)
		r.Header.Set("X-Filename", name)
		r.Header.Set("X-Action", "docker.inspect.get")
		r.Header.Set("X-Target", first)
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, r)
		if w.Code != 422 {
			t.Fatalf("filename %q: HTTP %d, expected 422", name, w.Code)
		}
	}
	if meta := check(t, f.upload(f.admin, "docker.inspect.get", first, bytes.NewReader([]byte("ok"))), 200); meta["id"] == "" {
		t.Fatal("valid upload lost its id")
	}
}
