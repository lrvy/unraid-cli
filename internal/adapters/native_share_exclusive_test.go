package adapters

import (
	"os"
	"path/filepath"
	"testing"
)

// Only shfs supplies this kernel attribute and the mounted pool. The native
// share/disk records, links, file metadata and filesystem calls stay real.
func fixtureExclusiveChecks() *exclusiveShareChecks {
	return &exclusiveShareChecks{
		location: func(*os.Root, string) (string, error) { return "cache", nil },
		mounted:  func(*os.Root, *os.Root) error { return nil },
	}
}

func TestExclusiveShareFileOperations(t *testing.T) {
	n := shareConfigFixture(t)
	n.exclusiveChecks = fixtureExclusiveChecks()
	parent := filepath.Join(n.mountDir, "user")
	physical := filepath.Join(n.mountDir, "cache", "Media")
	if err := os.MkdirAll(physical, 0700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(parent, "Media")
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../cache/Media", name); err != nil {
		t.Fatal(err)
	}
	shareTable(t, n, "shares", "[Media]\nexclusive=1\n")
	shareTable(t, n, "disks", "[cache]\ntype=Cache\nfsStatus=Mounted\n")
	if !n.smbSharePath("Media", physical) || n.smbSharePath("Media", filepath.Join(n.mountDir, "disk1", "Media")) {
		t.Fatal("Samba path does not select the verified exclusive pool")
	}
	fixtureFile(t, filepath.Join(physical, "example"), "preserved")
	out, err := n.ReadFile(t.Context(), "Media", "example")
	if err != nil || string(out.Bytes) != "preserved" {
		t.Fatalf("exclusive read: %v", err)
	}
	list, err := n.SearchFiles(t.Context(), "Media", ".", "ex*", 10)
	if err != nil || len(list.Items) != 1 || list.Items[0] != "example" {
		t.Fatalf("exclusive search: %v, %v", list, err)
	}
	const action = "shares.file.rename"
	req := ShareFileChange{Share: "Media", Path: "example", Destination: "renamed"}
	if _, err = n.FileVersion(t.Context(), "share:Media", action, req); err != nil {
		t.Fatal(err)
	}
	if _, err = n.ChangeFile(WithGrant(t.Context(), action, []string{"share:Media"}), action, req); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(physical, "renamed"))
	if err != nil || string(got) != "preserved" {
		t.Fatalf("physical rename: %v", err)
	}
	for _, tc := range []struct{ title, exclusive, mounted, loc string }{
		{"inactive", "no", "Mounted", "cache"},
		{"unmounted", "yes", "Unmounted", "cache"},
		{"absent location", "yes", "Mounted", ""},
		{"different location", "yes", "Mounted", "other"},
	} {
		t.Run(tc.title, func(t *testing.T) {
			shareTable(t, n, "shares", "[Media]\nexclusive="+tc.exclusive+"\n")
			shareTable(t, n, "disks", "[cache]\ntype=Cache\nfsStatus="+tc.mounted+"\n")
			n.exclusiveChecks.location = func(*os.Root, string) (string, error) { return tc.loc, nil }
			if _, e := n.ReadFile(t.Context(), "Media", "renamed"); e == nil {
				t.Fatal("unconfirmed exclusive share identity accepted")
			}
		})
	}
}
