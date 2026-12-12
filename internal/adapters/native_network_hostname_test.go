package adapters

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeNetworkHostnamePreservesBootConfig(t *testing.T) {
	for _, tc := range []struct{ name, original string }{
		{"dynamix CRLF", "COMMENT=\"before\"\r\nNAME=\"Tower\"\r\nPORT=\"80\"\r\n"},
		{"mixed", "COMMENT=\"before\"\nNAME=\"Tower\"\r\nPORT=\"80\""},
		{"unterminated NAME", "COMMENT=\"before\"\r\nNAME=\"Tower\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			n := NativeNetwork{root: root}
			putServiceFixture(t, n, ident, tc.original)
			ctx := WithGrant(t.Context(), "network.settings.update", []string{"host"})
			for _, name := range []string{"private-host", "Tower"} {
				ref, err := n.Hostname(ctx, name)
				if err != nil {
					t.Fatal(err)
				}
				b, err := os.ReadFile(n.path(ident))
				want := bytes.Replace([]byte(tc.original), []byte("NAME=\"Tower\""), []byte("NAME=\""+name+"\""), 1)
				if err != nil || !bytes.Equal(b, want) || ref.Ref != hash(string(want)) {
					t.Fatalf("saved hostname or original bytes did not match for %s", name)
				}
			}
		})
	}
}

func TestConfigAppendPreservesNewlines(t *testing.T) {
	for _, tc := range []struct{ original, expected string }{
		{"", "A=\"1\"\nB=\"2\"\n"},
		{"X=\"1\"\r\n", "X=\"1\"\r\nA=\"1\"\r\nB=\"2\"\r\n"},
		{"X=\"1\"\r\nY=\"1\"", "X=\"1\"\r\nY=\"1\"\r\nA=\"1\"\r\nB=\"2\""},
	} {
		out, err := patch([]byte(tc.original), map[string]string{"B": "2", "A": "1"})
		if err != nil || string(out) != tc.expected {
			t.Fatalf("new assignments: got %q, want %q, err %v", out, tc.expected, err)
		}
	}
}
