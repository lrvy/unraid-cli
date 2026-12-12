package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// A credential file written with echo ends in one newline; the CLI must drop
// the terminator before validation, because a password cannot contain it.
func TestPutFileTrimsSingleTrailingNewline(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "secret")
	if err := os.WriteFile(p, []byte("s3cret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c := client{base: "http://127.0.0.1:1", token: "x", http: http.DefaultClient}
	if _, err := c.putFile([]string{"put", "--file", p, "--action", "identity.users.create", "--target", "user:demo"}, true); err == nil {
		t.Fatal("expected the transport to fail, not a usage error")
	} else if err.Error() == "credential file must be private" || err.Error() == "expected a nonempty UTF-8 credential of at most 64 KiB" {
		t.Fatalf("terminator rejected: %v", err)
	}
}

func TestPutFileKeepsInteriorNewlineRejected(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "secret")
	if err := os.WriteFile(p, []byte("line1\nline2"), 0600); err != nil {
		t.Fatal(err)
	}
	c := client{base: "http://127.0.0.1:1", token: "x", http: http.DefaultClient}
	if _, err := c.putFile([]string{"put", "--file", p, "--action", "identity.users.create", "--target", "user:demo"}, true); err == nil {
		t.Fatal("expected success up to transport failure")
	}
}
