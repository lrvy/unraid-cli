package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const btrfsTestFS = "003fbce3-7598-42f4-9204-ff774edf992a"

type vmBtrfsFixture struct {
	n                       NativeVMs
	dir, store, xml, mounts string
	activeByInode           map[uint64]btrfsVMSubvol
	nextID, defaultID       uint64
	deletes                 int
	failDelete              bool
}

func newVMBtrfsFixture(t *testing.T) *vmBtrfsFixture {
	t.Helper()
	f := &vmBtrfsFixture{n: vmFixture(t), dir: "/mnt/cache/domains/" + testDomain, activeByInode: map[uint64]btrfsVMSubvol{}, nextID: 800, defaultID: 5}
	f.store = filepath.Join(filepath.Dir(f.dir), ".unraid-cli-btrfs-"+testDomain+"-First")
	vmWriteFile(t, f.n, "/boot/config/domain.cfg", "DOMAINDIR=/mnt/cache/domains\n")
	for _, name := range []string{"vda", "vdb"} {
		vmWriteFile(t, f.n, filepath.Join(f.dir, name+".raw"), name)
	}
	if err := os.MkdirAll(f.n.vmPath("/etc/libvirt/qemu"), 0700); err != nil {
		t.Fatal(err)
	}
	f.xml = strings.ReplaceAll(vmModelXML(testDomain, "test"), "<qemu:commandline/>", "")
	for _, name := range []string{"vda", "vdb"} {
		f.xml = strings.Replace(f.xml, "</devices>", checkpointDisk(name, filepath.Join(f.dir, name+".raw"), "raw")+"</devices>", 1)
	}
	f.mounts = `{"filesystems":[{"id":9,"target":"/mnt/cache","fstype":"btrfs","fsroot":"/","uuid":"` + btrfsTestFS + `"}]}`
	if err := f.assign(f.n.vmPath(f.dir), "-", false); err != nil {
		t.Fatal(err)
	}
	f.n.tool = f.run
	return f
}
func (f *vmBtrfsFixture) volume(path string) (uint64, btrfsVMSubvol, error) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, btrfsVMSubvol{}, err
	}
	inode := st.Sys().(*syscall.Stat_t).Ino
	return inode, f.activeByInode[inode], nil
}
func (f *vmBtrfsFixture) assign(path, parent string, ro bool) error {
	ino, _, err := f.volume(path)
	if err != nil {
		return err
	}
	f.nextID++
	f.activeByInode[ino] = btrfsVMSubvol{UUID: disk.ID(), Parent: parent, ID: f.nextID, Created: 10, Generation: 10, ReadOnly: ro}
	return nil
}
func (f *vmBtrfsFixture) run(_ context.Context, cmd string, a ...string) (string, error) {
	switch cmd {
	case virsh:
		switch a[0] {
		case "list":
			return testDomain, nil
		case "snapshot-list":
			return "", nil
		case "dominfo":
			return "UUID: " + testDomain + "\nManaged save: no", nil
		case "dumpxml":
			return f.xml, nil
		case "domstate":
			return "shut off", nil
		}
	case qemuImg:
		return `{"format":"raw","virtual-size":4096}`, nil
	case "/bin/findmnt":
		if slices.Equal(a, []string{"--list", "--json", "--output", "ID,TARGET,FSTYPE,FSROOT,UUID"}) {
			return f.mounts, nil
		}
	case btrfsProgram:
		if len(a) < 3 || a[0] != "subvolume" {
			return "", errTarget
		}
		path := a[len(a)-1]
		switch a[1] {
		case "get-default":
			return fmt.Sprintf("ID %d (FS_TREE)", f.defaultID), nil
		case "show":
			_, s, err := f.volume(path)
			if err != nil || s.ID == 0 {
				return "", errTarget
			}
			flags := "-"
			if s.ReadOnly {
				flags = "readonly"
			}
			return fmt.Sprintf("%s\n\tName: %s\n\tUUID: %s\n\tParent UUID: %s\n\tReceived UUID: -\n\tSubvolume ID: %d\n\tGeneration: %d\n\tGen at creation: %d\n\tFlags: %s\n\tSnapshot(s):\n", strings.TrimPrefix(path, f.n.vmPath("/mnt/cache")+"/"), filepath.Base(path), s.UUID, s.Parent, s.ID, s.Generation, s.Created, flags), nil
		case "snapshot":
			source := a[len(a)-2]
			_, s, err := f.volume(source)
			if err != nil {
				return "", err
			}
			if err = os.Mkdir(path, 0700); err != nil {
				return "", err
			}
			for _, drive := range []string{"vda.raw", "vdb.raw"} {
				from, to := filepath.Join(source, drive), filepath.Join(path, drive)
				b, err := os.ReadFile(from)
				if err != nil {
					return "", err
				}
				st, err := os.Stat(from)
				if err != nil {
					return "", err
				}
				if err = os.WriteFile(to, b, 0600); err != nil {
					return "", err
				}
				if err = os.Chtimes(to, st.ModTime(), st.ModTime()); err != nil {
					return "", err
				}
			}
			return "", f.assign(path, s.UUID, len(a) == 5 && a[2] == "-r")
		case "delete":
			if len(a) != 6 || a[2] != "--commit-after" || a[3] != "--subvolid" || path != f.n.vmPath("/mnt/cache") {
				return "", errTarget
			}
			if f.failDelete {
				return "", errors.New("error from delete")
			}
			for _, part := range []string{"snapshot", "restore"} {
				target := f.n.vmPath(filepath.Join(f.store, part))
				ino, s, err := f.volume(target)
				if err == nil && strconv.FormatUint(s.ID, 10) == a[4] {
					f.deletes++
					delete(f.activeByInode, ino)
					for _, drive := range []string{"vda.raw", "vdb.raw"} {
						if err = os.Remove(filepath.Join(target, drive)); err != nil {
							return "", err
						}
					}
					return "", os.Remove(target)
				}
			}
		case "list":
			if len(a) != 4 || a[2] != "-u" {
				return "", errTarget
			}
			var lines []string
			for _, s := range f.activeByInode {
				lines = append(lines, fmt.Sprintf("ID %d gen %d top level 5 uuid %s path domains/volume", s.ID, s.Generation, s.UUID))
			}
			return strings.Join(lines, "\n"), nil
		}
	}
	return "", fmt.Errorf("unexpected command %s %s", cmd, strings.Join(a, " "))
}

func vmBtrfsIn() map[string]any {
	return map[string]any{"target": testDomain, "drives": []any{"vda", "vdb"}, "method": "BTRFS", "name": "First", "confirm": true}
}
func (f *vmBtrfsFixture) change(t *testing.T, op string, in map[string]any) (Reference, error) {
	t.Helper()
	action := "vm.external_snapshot." + op
	version, err := f.n.btrfsSnapshotVersion(t.Context(), action, testDomain, in)
	if err != nil {
		return Reference{}, err
	}
	return f.n.changeBtrfsSnapshot(t.Context(), action, testDomain, in, version)
}

func TestBtrfsVMIndependentSnapshotAndRetirement(t *testing.T) {
	f := newVMBtrfsFixture(t)
	in := vmBtrfsIn()
	if _, err := f.change(t, "create", in); err != nil {
		t.Fatal(err)
	}
	list, err := f.n.ExternalSnapshots(t.Context(), testDomain)
	if err != nil || list.Values["First.method"] != "BTRFS" {
		t.Fatal(list, err)
	}
	if _, err = f.change(t, "create", in); err == nil {
		t.Fatal("collision accepted")
	}
	original, _ := os.ReadFile(f.n.vmPath(filepath.Join(f.store, "snapshot/vda.raw")))
	vmWriteFile(t, f.n, filepath.Join(f.dir, "vda.raw"), "changed")
	snapshot, _ := os.ReadFile(f.n.vmPath(filepath.Join(f.store, "snapshot/vda.raw")))
	if string(snapshot) != "vda" || string(original) != string(snapshot) {
		t.Fatal("snapshot changed")
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		if _, err = f.change(t, "revert", in); err != nil {
			t.Fatal(err)
		}
		live, err := os.ReadFile(f.n.vmPath(filepath.Join(f.dir, "vda.raw")))
		if err != nil || string(live) != "vda" {
			t.Fatal("active volume did not exchange", err)
		}
	}
	result, err := f.change(t, "remove", in)
	if err != nil || result.Values["snapshot_retained"] != "yes" {
		t.Fatal(result, err)
	}
	if _, err = os.Stat(f.n.vmPath(filepath.Join(f.store, "snapshot"))); err != nil {
		t.Fatal("removed checkpoint without disk deletion grant")
	}
}

func TestBtrfsVMFailedDeleteCanResume(t *testing.T) {
	f := newVMBtrfsFixture(t)
	in := vmBtrfsIn()
	if _, err := f.change(t, "create", in); err != nil {
		t.Fatal(err)
	}
	in["delete_images"] = true
	f.failDelete = true
	if _, err := f.change(t, "remove", in); err == nil {
		t.Fatal("suppressed delete error")
	}
	_, rows, _, err := f.n.externalDB("test")
	var record btrfsVMRecord
	if err != nil || json.Unmarshal(rows["First"], &record) != nil || !record.DeletePending {
		t.Fatal("lost durable deletion intent")
	}
	f.failDelete = false
	// Simulate a kernel commit before process exit: the old root is gone,
	// but the database still contains the pending record.
	if _, err = f.run(t.Context(), btrfsProgram, "subvolume", "delete", "--commit-after", "--subvolid", strconv.FormatUint(record.Snapshot.ID, 10), f.n.vmPath("/mnt/cache")); err != nil {
		t.Fatal(err)
	}
	result, err := f.change(t, "remove", in)
	if err != nil || result.Values["snapshot_retained"] != "no" || f.deletes != 1 {
		t.Fatal(result, err)
	}
}

func TestBtrfsVMPlanRejectsBroaderScope(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *vmBtrfsFixture, map[string]any)
	}{
		{"memory", func(_ *testing.T, _ *vmBtrfsFixture, in map[string]any) { in["memory"] = true }},
		{"branch", func(_ *testing.T, _ *vmBtrfsFixture, in map[string]any) { in["branch"] = "branch1" }},
		{"newer", func(_ *testing.T, _ *vmBtrfsFixture, in map[string]any) { in["newer"] = []any{"another"} }},
		{"default subvolume", func(_ *testing.T, f *vmBtrfsFixture, _ map[string]any) { f.defaultID = f.nextID }},
		{"unselected file", func(t *testing.T, f *vmBtrfsFixture, _ map[string]any) {
			vmWriteFile(t, f.n, filepath.Join(f.dir, "someone.raw"), "other")
		}},
		{"nested mount", func(_ *testing.T, f *vmBtrfsFixture, _ map[string]any) {
			f.mounts = strings.Replace(f.mounts, "]}", `,{"id":12,"target":"`+f.dir+`/vdb.raw","fstype":"tmpfs","fsroot":"/","uuid":null}]}`, 1)
		}},
		{"external alias", func(_ *testing.T, f *vmBtrfsFixture, _ map[string]any) {
			f.mounts = strings.Replace(f.mounts, "]}", `,{"id":12,"target":"/srv/alias","fstype":"btrfs","fsroot":"/domains","uuid":"`+btrfsTestFS+`"}]}`, 1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVMBtrfsFixture(t)
			in := vmBtrfsIn()
			tc.change(t, f, in)
			if _, err := f.change(t, "create", in); err == nil {
				t.Fatal("accepted wider scope")
			}
		})
	}
}

// Reconstruct the durable state seen after a process dies immediately following
// the kernel exchange. Recovery must not exchange the live clone a second time.
func TestBtrfsVMResumesPublishedRestore(t *testing.T) {
	f := newVMBtrfsFixture(t)
	in := vmBtrfsIn()
	if _, err := f.change(t, "create", in); err != nil {
		t.Fatal(err)
	}
	vmWriteFile(t, f.n, filepath.Join(f.dir, "vda.raw"), "modified")
	p, err := f.n.btrfsSnapshotPlan(t.Context(), "vm.external_snapshot.revert", testDomain, in)
	if err != nil {
		t.Fatal(err)
	}
	wanted, err := f.n.fsSnapshotTree(f.n.vmPath(p.snapPath), p.drives, false)
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(p.store, "restore")
	clone, err := f.n.btrfsCloneVM(t.Context(), p, p.snapPath, stage, p.snap, false, wanted)
	if err != nil {
		t.Fatal(err)
	}
	intent := btrfsVMRestore{Scope: p.scope, Snapshot: p.snap.UUID, Old: p.active, New: clone, OldFiles: btrfsVMFileSignature(p.files), CheckpointFiles: btrfsVMFileSignature(wanted)}
	marker := f.n.vmPath(filepath.Join(p.store, "restore.json"))
	if err = disk.Save(marker, intent); err != nil {
		t.Fatal(err)
	}
	live, temp, prepared := f.n.vmPath(p.dir), f.n.vmPath(p.dir)+".temporary", f.n.vmPath(stage)
	for _, parts := range [][2]string{{live, temp}, {prepared, live}, {temp, prepared}} {
		if err = os.Rename(parts[0], parts[1]); err != nil {
			t.Fatal(err)
		}
	}
	// A new VM write since publication cannot silently complete the old
	// request and free its recovery data.
	st, err := os.Stat(filepath.Join(live, "vda.raw"))
	if err != nil {
		t.Fatal(err)
	}
	vmWriteFile(t, f.n, filepath.Join(f.dir, "vda.raw"), "unexpected")
	if _, err = f.change(t, "revert", in); err == nil {
		t.Fatal("accepted changed clone")
	}
	vmWriteFile(t, f.n, filepath.Join(f.dir, "vda.raw"), "vda")
	if err = os.Chtimes(filepath.Join(live, "vda.raw"), st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	ref, err := f.change(t, "revert", in)
	if err != nil || ref.Values["active_subvolume_uuid"] != clone.UUID || f.deletes != 1 {
		t.Fatal(ref, err)
	}
	if _, err = os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("did not retire recovery intent", err)
	}
}

func TestBtrfsVMRejectsReplacedNativeIdentityAndForeignMetadata(t *testing.T) {
	for _, name := range []string{"substituted root", "read-write checkpoint", "generation changed", "foreign registry"} {
		t.Run(name, func(t *testing.T) {
			f := newVMBtrfsFixture(t)
			in := vmBtrfsIn()
			if _, err := f.change(t, "create", in); err != nil {
				t.Fatal(err)
			}
			path := f.n.vmPath(filepath.Join(f.store, "snapshot"))
			ino, s, err := f.volume(path)
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "substituted root":
				s.UUID = disk.ID()
			case "read-write checkpoint":
				s.ReadOnly = false
			case "generation changed":
				s.Generation++
			case "foreign registry":
				db, rows, _, err := f.n.externalDB("test")
				if err != nil {
					t.Fatal(err)
				}
				rows["Detached"] = json.RawMessage(`{"method":"QEMU","name":"Detached","backing":{"vda":["/mnt/user/domains/sibling/vda.raw"]}}`)
				if err = disk.Save(db, rows); err != nil {
					t.Fatal(err)
				}
			}
			f.activeByInode[ino] = s
			in["delete_images"] = true
			if _, err = f.change(t, "remove", in); err == nil || f.deletes != 0 {
				t.Fatal("deleted unverified native object")
			}
			if _, err = os.Stat(path); err != nil {
				t.Fatal("native snapshot missing")
			}
		})
	}
}

func TestBtrfsVMDispatchRequiresAllDisks(t *testing.T) {
	f := newVMBtrfsFixture(t)
	in := vmBtrfsIn()
	action := "vm.external_snapshot.create"
	_, keys, err := vmRequest(action, in)
	if err != nil {
		t.Fatal(err)
	}
	version, err := f.n.ManageVersion(t.Context(), action, keys[0], in)
	if err != nil {
		t.Fatal(err)
	}
	incomplete := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return strings.HasSuffix(key, "/vdb") })
	if len(incomplete) == len(keys) {
		t.Fatal("vdb scope missing from the catalog")
	}
	if _, err = f.n.Manage(WithGrant(t.Context(), action, incomplete), action, in, version); err == nil {
		t.Fatal("partial disk grant accepted")
	}
	grant := WithGrant(t.Context(), action, keys)
	if _, err = f.n.Manage(grant, action, in, version); err != nil {
		t.Fatal(err)
	}
}
