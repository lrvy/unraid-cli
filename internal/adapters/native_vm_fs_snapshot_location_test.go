package adapters

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type vmUserShareDiskFixture struct {
	*vmFSSnapshotFixture
	mount, fs, location, fileLocations, dirLocations string
}

func newVMUserShareDisk(t *testing.T) *vmUserShareDiskFixture {
	f := newVMFSSnapshot(t)
	u := &vmUserShareDiskFixture{vmFSSnapshotFixture: f, mount: f.n.vmPath("/mnt/user"), fs: "shfs fuse.shfs", location: "tank", fileLocations: "tank", dirLocations: "tank"}
	for _, d := range []string{"vda", "vdb"} {
		source := "/mnt/user/domains/" + testDomain + "/" + d + ".raw"
		physical := filepath.Join(fsSnapshotDir, d+".raw")
		b, err := os.ReadFile(f.n.vmPath(physical))
		if err != nil {
			t.Fatal(err)
		}
		vmWriteFile(t, f.n, source, string(b))
		stamp := time.Unix(1700000000, 0)
		if err := os.Chtimes(f.n.vmPath(source), stamp, stamp); err != nil {
			t.Fatal(err)
		}
		f.xml = strings.ReplaceAll(f.xml, physical, source)
	}
	vmWriteFile(t, f.n, "/boot/config/domain.cfg", "DOMAINDIR=\"/mnt/user/domains/\"\n")
	vmWriteFile(t, f.n, "/var/local/emhttp/disks.ini", "[tank]\ntype=\"Cache\"\nfsStatus=\"Mounted\"\nuuid=\"pool-identity\"\n")
	f.n.tool = func(ctx context.Context, cmd string, args ...string) (string, error) {
		switch cmd {
		case "/bin/findmnt":
			if slices.Equal(args, []string{"-n", "-o", "SOURCE,FSTYPE", "--mountpoint", f.n.vmPath("/mnt/user")}) {
				return u.fs, nil
			}
			if len(args) == 5 && slices.Equal(args[:4], []string{"-n", "-o", "TARGET", "--target"}) {
				return u.mount, nil
			}
		case "/usr/bin/getfattr":
			if len(args) != 6 || !slices.Equal(args[:4], []string{"--no-dereference", "--absolute-names", "--only-values", "-n"}) {
				t.Fatalf("unexpected shfs probe: %v", args)
			}
			if args[4] == "system.LOCATION" {
				return u.location, nil
			}
			if args[4] == "system.LOCATIONS" {
				if filepath.Ext(args[5]) == ".raw" {
					return u.fileLocations, nil
				}
				return u.dirLocations, nil
			}
		}
		return f.run(ctx, cmd, args...)
	}
	return u
}

func TestVMFSSnapshotMountedUserShare(t *testing.T) {
	f := newVMUserShareDisk(t)
	in := vmFSInput("First")
	if _, err := f.apply("create", in); err != nil {
		t.Fatal(err)
	}
	_, records, _, err := f.n.externalDB("test")
	if err != nil {
		t.Fatal(err)
	}
	var first externalRecord
	if err := json.Unmarshal(records["First"], &first); err != nil {
		t.Fatal(err)
	}
	for _, drive := range []string{"vda", "vdb"} {
		want := []string{filepath.Join("/mnt/user/domains", testDomain, drive+".raw")}
		if !slices.Equal(first.Backing[drive], want) || !slices.Equal(first.Backing["r"+drive], want) {
			t.Fatal("registry backing lost the XML source path", drive)
		}
	}
	f.checkRow("First", true)
	in["delete_images"] = true
	if _, err = f.apply("remove", in); err != nil {
		t.Fatal(err)
	}
}

func TestVMFSSnapshotRejectsAmbiguousUserShare(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*vmUserShareDiskFixture)
	}{
		{"different union mount", func(f *vmUserShareDiskFixture) { f.fs = "tmpfs tmpfs" }},
		{"nested mount", func(f *vmUserShareDiskFixture) { f.mount += "/domains" }},
		{"duplicate disk", func(f *vmUserShareDiskFixture) { f.fileLocations = "tank,cache" }},
		{"split directory", func(f *vmUserShareDiskFixture) { f.dirLocations = "cache,tank" }},
		{"relocated file", func(f *vmUserShareDiskFixture) { f.location = "cache" }},
		{"retired pool", func(f *vmUserShareDiskFixture) {
			vmWriteFile(f.t, f.n, "/var/local/emhttp/disks.ini", "[tank]\ntype=\"Cache\"\nfsStatus=\"Unmounted\"\nuuid=\"pool-identity\"\n")
		}},
		{"alias disagrees", func(f *vmUserShareDiskFixture) {
			vmWriteFile(f.t, f.n, "/mnt/user/domains/"+testDomain+"/vda.raw", "unrelated bytes")
		}},
		{"physical symlink", func(f *vmUserShareDiskFixture) {
			path := f.n.vmPath(fsSnapshotDir + "/vda.raw")
			if err := os.Rename(path, path+".aside"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(path+".aside", path); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVMUserShareDisk(t)
			tc.change(f)
			if _, err := f.n.ManageVersion(t.Context(), "vm.external_snapshot.create", "vm:"+testDomain, vmFSInput("First")); err == nil {
				t.Fatal("planned ambiguous alias")
			}
			if len(f.mutations) != 0 {
				t.Fatal(f.mutations)
			}
		})
	}
}
