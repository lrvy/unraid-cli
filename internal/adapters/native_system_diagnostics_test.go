package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestNativeSystemDiagnosticFailureCleansPrivateWorkspace(t *testing.T) {
	n := systemFixture(t)
	sentinel := n.path("/tmp/ntp.txt")
	systemFixtureFile(t, sentinel, "untouched")
	denied := errors.New("isolation unavailable")
	var work string
	n.tool = func(_ context.Context, cmd string, args ...string) (string, error) {
		if cmd != "/usr/bin/unshare" || !slices.Contains(args, "--mount") || !slices.Contains(args, "--ipc") || !slices.Contains(args, "--pid") || slices.Contains(args, "--net") {
			t.Fatal("incorrect collection namespaces")
		}
		work = args[len(args)-2]
		f, e := os.ReadFile(filepath.Join(work, "socket.filter"))
		if e != nil || !slices.Equal(f, diagnosticSocketFilter()) {
			t.Fatal("network restrictions missing from private workspace")
		}
		return "", denied
	}
	if _, e := n.Diagnostics(t.Context()); !errors.Is(e, denied) {
		t.Fatal("collection continued after isolation failure")
	}
	if _, e := os.Stat(work); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("private workspace survived failure")
	}
	if b, e := os.ReadFile(sentinel); e != nil || string(b) != "untouched" {
		t.Fatal("upstream temporary file changed")
	}
}
