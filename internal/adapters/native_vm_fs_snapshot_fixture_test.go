package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const fsSnapshotPool = "tank/domains/" + testDomain
const fsSnapshotDir = "/mnt/" + fsSnapshotPool

// The native entry points read ordinary files under the private root. Only
// virsh, qemu-img and ZFS itself are modelled here.
type vmFSSnapshotFixture struct {
	t                         *testing.T
	n                         NativeVMs
	xml, peerSaved, peerLive  string
	state, child, noop        string
	datasetGUID, snapshotGUID int
	nextSnapshot              int
	created                   map[string]int
	snapshots                 []string
	mutations                 []string
}

func newVMFSSnapshot(t *testing.T) *vmFSSnapshotFixture {
	t.Helper()
	f := &vmFSSnapshotFixture{t: t, n: vmFixture(t), state: "shut off", datasetGUID: 123, snapshotGUID: 456, created: map[string]int{}}
	f.n.tool = f.run
	var disks string
	for _, drive := range []string{"vda", "vdb"} {
		path := filepath.Join(fsSnapshotDir, drive+".raw")
		vmWriteFile(t, f.n, path, "checkpoint data for "+drive)
		stamp := time.Unix(1700000000, 0)
		if err := os.Chtimes(f.n.vmPath(path), stamp, stamp); err != nil {
			t.Fatal(err)
		}
		disks += checkpointDisk(drive, path, "raw")
	}
	f.xml = strings.Replace(vmModelXML(testDomain, "test"), "</devices>", disks+"</devices>", 1)
	f.xml = strings.Replace(f.xml, "<qemu:commandline/>", "", 1)
	vmWriteFile(t, f.n, "/boot/config/domain.cfg", "DOMAINDIR=\"/mnt/tank/domains/\"\n")
	vmWriteFile(t, f.n, "/proc/self/mountinfo", "42 1 0:55 / "+fsSnapshotDir+" rw - zfs "+fsSnapshotPool+" rw\n")
	if e := os.MkdirAll(f.n.vmPath("/etc/libvirt/qemu"), 0700); e != nil {
		t.Fatal(e)
	}
	return f
}

func (f *vmFSSnapshotFixture) run(_ context.Context, prog string, a ...string) (string, error) {
	f.t.Helper()
	if len(a) == 0 {
		f.t.Fatal("empty native invocation", prog)
	}
	switch prog {
	case virsh:
		switch a[0] {
		case "list":
			if !slices.Equal(a, []string{"list", "--all", "--uuid"}) {
				f.t.Fatal("incomplete domain inventory", a)
			}
			if f.peerSaved != "" {
				return testDomain + "\n" + otherDomain, nil
			}
			return testDomain, nil
		case "dumpxml":
			if a[1] == testDomain {
				return f.xml, nil
			}
			if a[1] == otherDomain && f.peerSaved != "" {
				if !slices.Contains(a, "--inactive") && f.peerLive != "" {
					return f.peerLive, nil
				}
				return f.peerSaved, nil
			}
		case "domstate":
			if a[1] == testDomain {
				return f.state, nil
			}
			if a[1] == otherDomain && f.peerSaved != "" {
				if f.peerLive != "" {
					return "running", nil
				}
				return "shut off", nil
			}
		case "dominfo":
			if a[1] == testDomain || a[1] == otherDomain && f.peerSaved != "" {
				return "UUID: " + a[1] + "\nManaged save: no", nil
			}
		case "snapshot-list":
			if len(a) != 3 || a[2] != "--name" || a[1] != testDomain && a[1] != otherDomain {
				f.t.Fatal("wrong snapshot inventory", a)
			}
			return "", nil
		}
	case qemuImg:
		path := a[len(a)-1]
		if a[0] == "info" && a[1] == "-f" && a[2] == "raw" && strings.HasPrefix(path, f.n.root+"/") {
			st, e := os.Stat(path)
			if e != nil {
				return "", e
			}
			return fmt.Sprintf(`{"format":"raw","virtual-size":%d}`, st.Size()), nil
		}
	case "/bin/findmnt":
		if slices.Equal(a, []string{"--list", "--json", "--output", "ID,TARGET,FSTYPE,FSROOT,UUID"}) {
			return `{"filesystems":[{"id":42,"target":"` + fsSnapshotDir + `","fstype":"zfs","fsroot":"/","uuid":null}]}`, nil
		}
	case "/usr/sbin/zfs":
		if len(a) == 6 && slices.Equal(a[:4], []string{"get", "-Hp", "-o", "value"}) && a[5] == fsSnapshotPool {
			if name, ok := strings.CutPrefix(a[4], "written@"); ok && slices.Contains(f.snapshots, name) {
				for _, file := range []string{"vda.raw", "vdb.raw"} {
					current, e := os.ReadFile(f.n.vmPath(filepath.Join(fsSnapshotDir, file)))
					if e != nil {
						return "", e
					}
					saved, e := os.ReadFile(f.n.vmPath(filepath.Join(fsSnapshotDir, ".zfs", "snapshot", name, file)))
					if e != nil {
						return "", e
					}
					if !bytes.Equal(current, saved) {
						return "4096", nil
					}
				}
				return "0", nil
			}
		}
		if a[0] == "list" && a[len(a)-1] == fsSnapshotPool {
			switch {
			case slices.Equal(a, []string{"list", "-Hp", "-r", "-t", "filesystem,volume", "-o", "name,type,guid,mountpoint,mounted", fsSnapshotPool}):
				return fmt.Sprintf("%s\tfilesystem\t%d\t%s\tyes%s", fsSnapshotPool, f.datasetGUID, fsSnapshotDir, f.child), nil
			case slices.Equal(a, []string{"list", "-Hp", "-d", "1", "-t", "snapshot", "-s", "createtxg", "-o", "name,guid,createtxg,creation,userrefs,clones,defer_destroy", fsSnapshotPool}):
				var rows []string
				for _, name := range f.snapshots {
					i := f.created[name]
					rows = append(rows, fmt.Sprintf("%s@%s\t%d\t%d\t%d\t0\t-\toff", fsSnapshotPool, name, i+f.snapshotGUID, i+100, i+1700000000))
				}
				return strings.Join(rows, "\n"), nil
			}
		}
		if len(a) == 2 && slices.Contains([]string{"snapshot", "rollback", "destroy"}, a[0]) {
			name, ok := strings.CutPrefix(a[1], fsSnapshotPool+"@")
			if !ok || !externalName.MatchString(name) {
				f.t.Fatal("unscoped ZFS mutation", a)
			}
			f.mutations = append(f.mutations, strings.Join(a, " "))
			if f.noop == a[0] {
				return "", nil
			}
			view := f.n.vmPath(filepath.Join(fsSnapshotDir, ".zfs", "snapshot", name))
			i := slices.Index(f.snapshots, name)
			switch a[0] {
			case "snapshot":
				if i >= 0 {
					return "", errTarget
				}
				if e := os.MkdirAll(view, 0700); e != nil {
					f.t.Fatal(e)
				}
				f.copyDisks(f.n.vmPath(fsSnapshotDir), view)
				f.created[name] = f.nextSnapshot
				f.nextSnapshot++
				f.snapshots = append(f.snapshots, name)
			case "rollback":
				if i != len(f.snapshots)-1 || i < 0 {
					return "", errTarget
				}
				f.copyDisks(view, f.n.vmPath(fsSnapshotDir))
			case "destroy":
				if i < 0 {
					return "", errTarget
				}
				if e := os.RemoveAll(view); e != nil {
					f.t.Fatal(e)
				}
				f.snapshots = slices.Delete(f.snapshots, i, i+1)
			}
			return "", nil
		}
	}
	f.t.Fatalf("unexpected native command %s %v", prog, a)
	return "", errTarget
}

func (f *vmFSSnapshotFixture) copyDisks(src, dst string) {
	f.t.Helper()
	for _, file := range []string{"vda.raw", "vdb.raw"} {
		from, to := filepath.Join(src, file), filepath.Join(dst, file)
		data, e := os.ReadFile(from)
		if e != nil {
			f.t.Fatal(e)
		}
		st, e := os.Stat(from)
		if e != nil {
			f.t.Fatal(e)
		}
		if e = os.WriteFile(to, data, 0600); e != nil {
			f.t.Fatal(e)
		}
		if e = os.Chtimes(to, st.ModTime(), st.ModTime()); e != nil {
			f.t.Fatal(e)
		}
	}
}

func vmFSInput(name string) map[string]any {
	return map[string]any{"target": testDomain, "name": name, "method": "ZFS", "confirm": true, "drives": []any{"vda", "vdb"}}
}

func (f *vmFSSnapshotFixture) keys(op string, in map[string]any) []string {
	f.t.Helper()
	_, keys, err := vmRequest("vm.external_snapshot."+op, in)
	if err != nil {
		f.t.Fatal(op, "target resolution", err)
	}
	return keys
}

func (f *vmFSSnapshotFixture) apply(op string, in map[string]any) (Reference, error) {
	f.t.Helper()
	action := "vm.external_snapshot." + op
	keys := f.keys(op, in)
	v, e := f.n.ManageVersion(f.t.Context(), action, keys[0], in)
	if e != nil {
		return Reference{}, e
	}
	return f.n.Manage(WithGrant(f.t.Context(), action, keys), action, in, v)
}

func (f *vmFSSnapshotFixture) checkRow(name string, published bool) {
	f.t.Helper()
	_, rows, _, e := f.n.externalDB("test")
	if e != nil {
		f.t.Fatal(e)
	}
	raw, ok := rows[name]
	if ok != published {
		f.t.Fatalf("snapshot registry %s exists = %t, want %t", name, ok, published)
	}
	if ok {
		var r struct{ Name, State, Method, XML string }
		if json.Unmarshal(raw, &r) != nil || r.Name != name || r.State != "shutoff" || r.Method != "ZFS" || !strings.Contains(r.XML, testDomain) {
			f.t.Fatalf("snapshot database membership has incorrect VM or method for %q", name)
		}
	}
}
