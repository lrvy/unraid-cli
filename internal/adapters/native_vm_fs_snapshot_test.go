package adapters

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestVMFSSnapshotZFSOfflineLifecycle(t *testing.T) {
	f := newVMFSSnapshot(t)
	in := vmFSInput("First")
	peerFile := "/mnt/tank/domains/peer/independent.raw"
	vmWriteFile(t, f.n, peerFile, "independent peer contents")
	f.peerSaved = vmFSSnapshotPeer(peerFile)
	created, e := f.apply("create", in)
	if e != nil {
		t.Fatal("create", e)
	}
	if created.Ref != "First" || created.Values["uuid"] != testDomain || created.Values["method"] != "ZFS" || created.Values["drives"] != "2" || created.Values["registered"] != "true" || created.Values["snapshot_present"] != "true" || created.Values["dataset_guid"] != "123" || created.Values["snapshot_guid"] != "456" || created.Values["createtxg"] != "100" {
		t.Fatal("incorrect native create receipt", created)
	}
	f.checkRow("First", true)
	list, e := f.n.ExternalSnapshots(t.Context(), testDomain)
	if e != nil || list.Values["First.method"] != "ZFS" {
		t.Fatal("ZFS inventory", list, e)
	}
	for _, drive := range []string{"vda", "vdb"} {
		path := filepath.Join(fsSnapshotDir, drive+".raw")
		vmWriteFile(t, f.n, path, "modified guest disk "+drive)
		stamp := time.Unix(1500000000, 0)
		if e := os.Chtimes(f.n.vmPath(path), stamp, stamp); e != nil {
			t.Fatal(e)
		}
	}
	reverted, e := f.apply("revert", in)
	if e != nil {
		t.Fatal("revert", e)
	}
	if reverted.Ref != "First" || reverted.Values["snapshot_guid"] != created.Values["snapshot_guid"] || reverted.Values["snapshot_present"] != "false" || reverted.Values["registered"] != "false" {
		t.Fatal("incorrect rollback receipt", reverted)
	}
	for _, drive := range []string{"vda", "vdb"} {
		data, e := os.ReadFile(f.n.vmPath(filepath.Join(fsSnapshotDir, drive+".raw")))
		if e != nil || string(data) != "checkpoint data for "+drive {
			t.Fatal("disk did not revert", drive, e)
		}
	}
	f.checkRow("First", false)
	if len(f.snapshots) != 0 {
		t.Fatal("consumed ZFS snapshot remains", f.snapshots)
	}
	in = vmFSInput("Second")
	if _, e := f.apply("create", in); e != nil {
		t.Fatal("second create", e)
	}
	in["delete_images"] = true
	if _, e := f.apply("remove", in); e != nil {
		t.Fatal("remove", e)
	}
	f.checkRow("Second", false)
	untouched, e := os.ReadFile(f.n.vmPath(peerFile))
	if e != nil || string(untouched) != "independent peer contents" {
		t.Fatal("sibling disk changed", e)
	}
	expected := []string{"snapshot " + fsSnapshotPool + "@First", "rollback " + fsSnapshotPool + "@First", "destroy " + fsSnapshotPool + "@First", "snapshot " + fsSnapshotPool + "@Second", "destroy " + fsSnapshotPool + "@Second"}
	if !slices.Equal(f.mutations, expected) || len(f.snapshots) != 0 {
		t.Fatal("unexpected physical effects", f.mutations, f.snapshots)
	}
}

func vmFSSnapshotPeer(path string) string {
	raw := strings.Replace(vmModelXML(otherDomain, "peer"), "<qemu:commandline/>", "", 1)
	return strings.Replace(raw, "</devices>", checkpointDisk("vda", path, "raw")+"</devices>", 1)
}

func TestVMFSSnapshotZFSRejectsUnownedInputs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*vmFSSnapshotFixture, map[string]any)
	}{
		{"one drive omitted", func(f *vmFSSnapshotFixture, in map[string]any) { in["drives"] = []any{"vda"} }},
		{"sibling file", func(f *vmFSSnapshotFixture, _ map[string]any) {
			vmWriteFile(f.t, f.n, fsSnapshotDir+"/other.txt", "not a VM disk")
		}},
		{"child dataset", func(f *vmFSSnapshotFixture, _ map[string]any) {
			f.child = "\n" + fsSnapshotPool + "/sibling\tfilesystem\t888\t" + fsSnapshotDir + "/sibling\tyes"
		}},
		{"saved peer definition", func(f *vmFSSnapshotFixture, _ map[string]any) {
			f.peerSaved = vmFSSnapshotPeer(fsSnapshotDir + "/vda.raw")
		}},
		{"peer using user share alias", func(f *vmFSSnapshotFixture, _ map[string]any) {
			f.peerSaved = vmFSSnapshotPeer("/mnt/user/domains/" + testDomain + "/vda.raw")
		}},
		{"only active peer uses disk", func(f *vmFSSnapshotFixture, _ map[string]any) {
			f.peerSaved = strings.Replace(vmModelXML(otherDomain, "peer"), "<qemu:commandline/>", "", 1)
			f.peerLive = vmFSSnapshotPeer(fsSnapshotDir + "/vdb.raw")
		}},
		{"peer snapshot registry", func(f *vmFSSnapshotFixture, _ map[string]any) {
			f.peerSaved = strings.Replace(vmModelXML(otherDomain, "peer"), "<qemu:commandline/>", "", 1)
			record := map[string]any{"PeerCheckpoint": map[string]any{
				"name": "PeerCheckpoint", "method": "QEMU", "state": "shutoff", "domain_uuid": otherDomain,
				"backing": map[string][]string{"vda": {fsSnapshotDir + "/vda.raw"}},
			}}
			body, e := json.Marshal(record)
			if e != nil {
				f.t.Fatal(e)
			}
			vmWriteFile(f.t, f.n, "/etc/libvirt/qemu/snapshotdb/peer/snapshots.db", string(body))
		}},
		{"bind over disk", func(f *vmFSSnapshotFixture, _ map[string]any) {
			vmWriteFile(f.t, f.n, "/proc/self/mountinfo", "42 1 0:55 / "+fsSnapshotDir+" rw - zfs "+fsSnapshotPool+" rw\n"+
				"43 42 0:56 /victim.raw "+fsSnapshotDir+"/vda.raw rw - zfs tank/other rw\n")
		}},
		{"disk is a hard link", func(f *vmFSSnapshotFixture, _ map[string]any) {
			if err := os.Link(f.n.vmPath(fsSnapshotDir+"/vda.raw"), f.n.vmPath("/other-vm.raw")); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"running domain", func(f *vmFSSnapshotFixture, _ map[string]any) { f.state = "running" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVMFSSnapshot(t)
			in := vmFSInput("Denied")
			tc.change(f, in)
			a := "vm.external_snapshot.create"
			keys := f.keys("create", in)
			if _, e := f.n.ManageVersion(t.Context(), a, keys[0], in); e == nil {
				t.Fatal("invalid scope received preflight version")
			}
			if _, e := f.n.Manage(WithGrant(t.Context(), a, keys), a, in); e == nil || len(f.mutations) != 0 {
				t.Fatal("rejection did not protect dataset", e, f.mutations)
			}
			f.checkRow("Denied", false)
		})
	}
}

func TestVMFSSnapshotExactGrantAndStalePlan(t *testing.T) {
	f := newVMFSSnapshot(t)
	const a = "vm.external_snapshot.create"
	in := vmFSInput("Scoped")
	keys := f.keys("create", in)
	want := []string{"vm:" + testDomain, "snapshot:" + testDomain + "/Scoped", "vm-disk:" + testDomain + "/vda", "vm-disk:" + testDomain + "/vdb"}
	if !slices.Equal(keys, want) {
		t.Fatal("per-resource grants", keys)
	}
	var version string
	for _, key := range keys {
		v, e := f.n.ManageVersion(t.Context(), a, key, in)
		if e != nil || v == "" || version != "" && v != version {
			t.Fatal("unstable resource plan", key, v, e)
		}
		version = v
	}
	if _, e := f.n.ManageVersion(t.Context(), a, "vm:"+otherDomain, in); e == nil {
		t.Fatal("unrelated scope received preflight version")
	}
	for i := range keys {
		granted := slices.Delete(slices.Clone(keys), i, i+1)
		if _, e := f.n.Manage(WithGrant(t.Context(), a, granted), a, in, version); e == nil {
			t.Fatal("accepted missing scope", keys[i])
		}
	}
	f.datasetGUID++
	if _, e := f.n.Manage(WithGrant(t.Context(), a, keys), a, in, version); e == nil {
		t.Fatal("stale same-name dataset accepted")
	}
	if len(f.mutations) != 0 {
		t.Fatal("authorization or stale plan reached native writer", f.mutations)
	}
	f.checkRow("Scoped", false)
}

func TestVMFSSnapshotBtrfsRequiresMatchingFilesystem(t *testing.T) {
	for _, op := range []string{"create", "revert", "remove"} {
		t.Run(op, func(t *testing.T) {
			f := newVMFSSnapshot(t)
			in := vmFSInput("NoChange")
			in["method"] = "BTRFS"
			a := "vm.external_snapshot." + op
			_, keys, err := vmRequest(a, in)
			if err != nil {
				return
			} // The catalog may reject this method before dispatch.
			if _, err := f.n.ManageVersion(t.Context(), a, keys[0], in); err == nil {
				t.Fatal("non-operational Btrfs method received plan")
			}
			if _, err := f.n.Manage(WithGrant(t.Context(), a, keys), a, in); err == nil || len(f.mutations) != 0 {
				t.Fatal("unsupported method dispatched", err, f.mutations)
			}
			f.checkRow("NoChange", false)
		})
	}
}

func TestVMFSSnapshotRequiresNativeReadback(t *testing.T) {
	for _, op := range []string{"create", "revert", "remove"} {
		t.Run(op, func(t *testing.T) {
			f := newVMFSSnapshot(t)
			in := vmFSInput("Readback")
			if op != "create" {
				if _, e := f.apply("create", in); e != nil {
					t.Fatal("fixture snapshot", e)
				}
				f.mutations = nil
			}
			switch op {
			case "create":
				f.noop = "snapshot"
			case "revert":
				f.noop = "rollback"
				// Keep size and timestamp unchanged. Only written@ proves the
				// simulated rollback left different disk contents in place.
				file := f.n.vmPath(fsSnapshotDir + "/vdb.raw")
				initial, e := os.Stat(file)
				if e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(file, bytes.Repeat([]byte("x"), int(initial.Size())), 0600); e != nil {
					t.Fatal(e)
				}
				if e = os.Chtimes(file, initial.ModTime(), initial.ModTime()); e != nil {
					t.Fatal(e)
				}
			case "remove":
				f.noop = "destroy"
				in["delete_images"] = true
			}
			if _, e := f.apply(op, in); e == nil {
				t.Fatal("zero-exit with no native change succeeded")
			}
			want := []string{f.noop + " " + fsSnapshotPool + "@Readback"}
			if !slices.Equal(f.mutations, want) {
				t.Fatal("unexpected native mutations", f.mutations, "want", want)
			}
			f.checkRow("Readback", op != "create")
		})
	}
}

func TestVMFSSnapshotRechecksSavedContents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*vmFSSnapshotFixture)
	}{
		{"unowned snapshot member", func(f *vmFSSnapshotFixture) {
			vmWriteFile(f.t, f.n, fsSnapshotDir+"/.zfs/snapshot/First/other.raw", "unrelated")
		}},
		{"same name different snapshot GUID", func(f *vmFSSnapshotFixture) { f.snapshotGUID++ }},
		{"changed VM definition", func(f *vmFSSnapshotFixture) { f.xml = strings.Replace(f.xml, "65536", "131072", 1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVMFSSnapshot(t)
			in := vmFSInput("First")
			if _, e := f.apply("create", in); e != nil {
				t.Fatal(e)
			}
			f.mutations = nil
			tc.change(f)
			if _, e := f.apply("revert", in); e == nil || len(f.mutations) != 0 {
				t.Fatal("unsafe rollback", e, f.mutations)
			}
			f.checkRow("First", true)
		})
	}
}

func TestVMFSSnapshotMetadataOnlyRemoveRetainsData(t *testing.T) {
	f := newVMFSSnapshot(t)
	in := vmFSInput("Keep")
	if _, e := f.apply("create", in); e != nil {
		t.Fatal(e)
	}
	f.mutations = nil
	if _, e := f.apply("remove", in); e != nil {
		t.Fatal(e)
	}
	if len(f.mutations) != 0 || !slices.Equal(f.snapshots, []string{"Keep"}) {
		t.Fatal("metadata retirement changed native snapshot", f.mutations, f.snapshots)
	}
	f.checkRow("Keep", false)
}

// Stock VM Manager's offline ZFS row stores the domain XML and image paths
// and can omit the VM UUID, GUIDs, disks, and primarypath.
func TestVMFSSnapshotStockOfflineRecord(t *testing.T) {
	f := newVMFSSnapshot(t)
	in := vmFSInput("Stock")
	if _, err := f.run(t.Context(), "/usr/sbin/zfs", "snapshot", fsSnapshotPool+"@Stock"); err != nil {
		t.Fatal(err)
	}
	backing := map[string][]string{}
	for _, d := range []string{"vda", "vdb"} {
		backing[d] = []string{fsSnapshotDir + "/" + d + ".raw"}
		backing["r"+d] = backing[d]
	}
	row := map[string]any{
		"name": "Stock", "parent": "", "state": "shutoff", "desc": "", "xml": f.xml,
		"method": "ZFS", "primarypath": nil, "creationtime": "1700000000", "backing": backing,
		"memory": map[string]any{"@attributes": map[string]any{"snapshot": "no"}},
	}
	write := func() {
		t.Helper()
		data, err := json.Marshal(map[string]any{"Stock": row})
		if err != nil {
			t.Fatal(err)
		}
		vmWriteFile(t, f.n, "/etc/libvirt/qemu/snapshotdb/test/snapshots.db", string(data))
	}
	write()
	if view, err := f.n.ExternalSnapshots(t.Context(), testDomain); err != nil || view.Values["Stock.method"] != "ZFS" {
		t.Fatal("unreadable stock snapshot", view, err)
	}
	f.mutations = nil
	row["creationtime"] = "1700000001"
	write()
	if _, err := f.apply("revert", in); err == nil || len(f.mutations) != 0 {
		t.Fatal("legacy row bound to another creation time", err, f.mutations)
	}
	row["creationtime"] = "1700000000"
	write()
	r, err := f.apply("revert", in)
	if err != nil || r.Ref != "Stock" || r.Values["registered"] != "false" || r.Values["snapshot_present"] != "false" {
		t.Fatal("stock rollback", r, err)
	}
	f.checkRow("Stock", false)
}
