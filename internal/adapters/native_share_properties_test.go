package adapters

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSharePropertiesNative(t *testing.T) {
	n := shareConfigFixture(t)
	shareTable(t, n, "disks", "[disk1]\ntype=Data\nfsStatus=Mounted\n[cache]\ntype=Cache\nfsStatus=Mounted\n[cache2]\ntype=Cache\nfsStatus=Mounted\n")
	for _, base := range []string{"user", "disk1", "cache"} {
		d := filepath.Join(n.mountPath(), base, "Media", "dir")
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		fixtureFile(t, filepath.Join(d, "item"), "abcdef")
	}
	link := filepath.Join(n.mountPath(), "user", "Media", "dir", "outside")
	if err := os.Symlink("/does-not-exist", link); err != nil {
		t.Fatal(err)
	}
	got, err := n.FileProperties(t.Context(), "Media", []string{"dir"})
	if err != nil || got.Files != 2 || got.Directories != 1 || got.Bytes != 6+int64(len("/does-not-exist")) || len(got.Locations) != 2 || got.Locations[0] != "cache" || got.Locations[1] != "disk1" || got.ModifiedAt.IsZero() {
		t.Fatalf("properties %#v: %v", got, err)
	}
	if _, err = n.FileProperties(t.Context(), "Media", []string{"dir", "dir/item"}); err == nil {
		t.Fatal("overlapping selection accepted")
	}
}
