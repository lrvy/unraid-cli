package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShareRenameNativeFormAndReadback(t *testing.T) {
	n := shareConfigFixture(t)
	calls := 0
	fixtureFile(t, filepath.Join(n.mountPath(), "user", "Media", "example"), "payload")
	n.tool = func(ctx context.Context, bin string, args ...string) (string, error) {
		form := expectShareForm(t, bin, args)
		calls++
		if form.Get("cmdEditShare") != "Apply" || form.Get("shareNameOrig") != "Media" || form.Get("shareName") != "Archive" || form.Get("shareAllocator") != "highwater" {
			t.Fatalf("wrong rename form: %v", form)
		}
		for _, ang := range [][2]string{{filepath.Join(n.configDir, "Media.cfg"), filepath.Join(n.configDir, "Archive.cfg")}, {filepath.Join(n.mountPath(), "user", "Media"), filepath.Join(n.mountPath(), "user", "Archive")}, {filepath.Join(n.mountPath(), "disk1", "Media"), filepath.Join(n.mountPath(), "disk1", "Archive")}} {
			if err := os.Rename(ang[0], ang[1]); err != nil {
				t.Fatal(err)
			}
		}
		for _, table := range []string{"shares", "sec", "sec_nfs"} {
			path := filepath.Join(n.stateDir, table+".ini")
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			fixtureFile(t, path, strings.ReplaceAll(string(b), "Media", "Archive"))
		}
		return "", nil
	}
	if _, err := n.Rename(WithGrant(t.Context(), shareRenameAction, []string{"share:Media"}), "Media", "Archive"); !errors.Is(err, ErrNotApplied) || calls > 0 {
		t.Fatal("incomplete grant")
	}
	if _, err := n.RenameVersion(t.Context(), "share:Other", "Media", "Other"); err == nil {
		t.Fatal("existing destination accepted")
	}
	if err := os.Mkdir(filepath.Join(n.mountPath(), "disk1", "Remainder"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := n.RenameVersion(t.Context(), "share:Remainder", "Media", "Remainder"); err == nil {
		t.Fatal("unadvertised destination directory on backing disk accepted")
	}
	ev, err := n.Rename(WithGrant(t.Context(), shareRenameAction, []string{"share:Archive", "share:Media"}), "Media", "Archive")
	if err != nil || calls != 1 || ev.Values["name"] != "Archive" {
		t.Fatalf("rename %v: %v", ev, err)
	}
	bytes, err := os.ReadFile(filepath.Join(n.mountPath(), "user", "Archive", "example"))
	if err != nil || string(bytes) != "payload" {
		t.Fatal("content missing")
	}
}
