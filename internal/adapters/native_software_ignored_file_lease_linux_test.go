package adapters

import (
	"errors"
	"io"
	"os"
	"testing"
)

func TestIgnoredFileLinuxHeldDescriptors(t *testing.T) {
	fixture := func(t *testing.T) (NativeSoftware, string, softwareCacheSnapshot) {
		t.Helper()
		n := softwareFixture(t)
		path := n.path("/tmp/unraidcheck/ignored.json")
		osFixtureWrite(t, path, "original")
		before, err := n.readIgnoredFile()
		if err != nil {
			t.Fatal(err)
		}
		return n, path, before
	}
	for _, tc := range []struct {
		name   string
		remove bool
	}{{"update with writer", false}, {"clear with writer", true}} {
		t.Run(tc.name, func(t *testing.T) {
			n, path, before := fixture(t)
			// Open without truncation so the inode generation still matches
			// the plan. This denial must come from the kernel read lease.
			writer, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Close()
			held, err := writer.Stat()
			if err != nil {
				t.Fatal(err)
			}
			var after []byte
			if !tc.remove {
				after = []byte("candidate")
			}
			if err := n.commitIgnoredFile(before, after, tc.remove); !errors.Is(err, ErrNotApplied) {
				t.Fatalf("operation with active writer returned %v", err)
			}
			fresh, err := os.Stat(path)
			if err != nil || !os.SameFile(fresh, held) {
				t.Fatalf("the writer's inode no longer owns the live name: %v", err)
			}
			if _, err := io.WriteString(writer, "-stock"); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != "original-stock" {
				t.Fatalf("live bytes after stock write = %q, err = %v", got, err)
			}
		})
	}

	t.Run("update with reader", func(t *testing.T) {
		n, path, before := fixture(t)
		reader, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		original, err := reader.Stat()
		if err != nil {
			t.Fatal(err)
		}
		if err := n.commitIgnoredFile(before, []byte("candidate"), false); err != nil {
			t.Fatal("read-only descriptor blocked replacement", err)
		}
		updated, err := os.Stat(path)
		if err != nil || os.SameFile(original, updated) {
			t.Fatalf("replacement inode missing: %v", err)
		}
		old, err := io.ReadAll(reader)
		if err != nil || string(old) != "original" {
			t.Fatalf("held reader bytes = %q, err = %v", old, err)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != "candidate" {
			t.Fatalf("new live bytes = %q, err = %v", got, err)
		}
	})
}
