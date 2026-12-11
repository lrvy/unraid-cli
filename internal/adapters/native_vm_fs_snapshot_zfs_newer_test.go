package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const ancestorAction = "vm.external_snapshot.revert"

func newZFSAncestorFixture(t *testing.T) (*vmFSSnapshotFixture, map[string]any) {
	t.Helper()
	f := newVMFSSnapshot(t)
	const peer = "/mnt/tank/domains/peer/untouched.raw"
	vmWriteFile(t, f.n, peer, "peer contents")
	f.peerSaved = vmFSSnapshotPeer(peer)
	// Keep one earlier point as a control. Each generation has different
	// payloads on both disks, even though sizes and mtimes are identical.
	for _, mark := range []string{"P", "A", "B", "C", "D"} {
		for _, drive := range []string{"vda", "vdb"} {
			path := f.n.vmPath(filepath.Join(fsSnapshotDir, drive+".raw"))
			if e := os.WriteFile(path, []byte(drive+"-"+mark), 0600); e != nil {
				t.Fatal(e)
			}
			stamp := time.Unix(1700000000, 0)
			if e := os.Chtimes(path, stamp, stamp); e != nil {
				t.Fatal(e)
			}
		}
		if mark != "D" {
			if _, e := f.apply("create", vmFSInput(mark)); e != nil {
				t.Fatal("create", mark, e)
			}
		}
	}
	f.mutations = nil
	in := vmFSInput("A")
	in["newer"] = []any{"B", "C"}
	return f, in
}

func ancestorCommand(verb, name string) string { return verb + " " + fsSnapshotPool + "@" + name }

func checkZFSAncestorDone(t *testing.T, f *vmFSSnapshotFixture, r Reference) {
	t.Helper()
	if r.Ref != "A" || r.Values["newer_retired"] != "2" || r.Values["registered"] != "false" || r.Values["snapshot_present"] != "false" || r.Values["snapshot_guid"] != "457" {
		t.Fatal("incorrect ancestor receipt", r)
	}
	want := []string{ancestorCommand("destroy", "C"), ancestorCommand("destroy", "B"), ancestorCommand("rollback", "A"), ancestorCommand("destroy", "A")}
	if !slices.Equal(f.mutations, want) || !slices.Equal(f.snapshots, []string{"P"}) {
		t.Fatal("wrong native effects", f.mutations, f.snapshots)
	}
	for _, name := range []string{"A", "B", "C"} {
		f.checkRow(name, false)
	}
	f.checkRow("P", true)
	for _, d := range []string{"vda", "vdb"} {
		data, e := os.ReadFile(f.n.vmPath(filepath.Join(fsSnapshotDir, d+".raw")))
		if e != nil || string(data) != d+"-A" {
			t.Fatal(d, "wrong rollback contents", string(data), e)
		}
	}
	data, e := os.ReadFile(f.n.vmPath("/mnt/tank/domains/peer/untouched.raw"))
	if e != nil || string(data) != "peer contents" {
		t.Fatal("changed peer", e)
	}
	if _, e := os.Lstat(f.n.vmPath("/etc/libvirt/qemu/snapshotdb/test/.unraid-cli-zfs-revert.json")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("journal remains", e)
	}
}

func TestVMFSSnapshotZFSAncestor(t *testing.T) {
	f, in := newZFSAncestorFixture(t)
	keys := f.keys("revert", in)
	version, e := f.n.ManageVersion(t.Context(), ancestorAction, keys[0], in)
	if e != nil || version == "" {
		t.Fatal("ancestor preflight", e)
	}
	for _, key := range []string{"vm:" + testDomain, "snapshot:" + testDomain + "/A", "snapshot:" + testDomain + "/B", "snapshot:" + testDomain + "/C", "vm-disk:" + testDomain + "/vda", "vm-disk:" + testDomain + "/vdb"} {
		i := slices.Index(keys, key)
		if i < 0 {
			t.Fatal("missing required key", key)
		}
		reduced := slices.Delete(slices.Clone(keys), i, i+1)
		if _, e := f.n.Manage(WithGrant(t.Context(), ancestorAction, reduced), ancestorAction, in, version); e == nil {
			t.Fatal("missing grant accepted", key)
		}
	}
	for _, set := range [][]any{{"C"}, {"B", "B"}, {"B", "C", "P"}, {}, {"C", "A"}} {
		in["newer"] = set
		_, issued, e := vmRequest(ancestorAction, in)
		if e == nil {
			if _, e = f.n.ManageVersion(t.Context(), ancestorAction, issued[0], in); e == nil {
				t.Fatal("accepted incomplete or unrelated newer", set)
			}
			if _, e = f.n.Manage(WithGrant(t.Context(), ancestorAction, issued), ancestorAction, in); e == nil {
				t.Fatal("invalid newer reached native writer", set)
			}
		}
	}
	if len(f.mutations) != 0 {
		t.Fatal("rejected grants or inputs changed ZFS", f.mutations)
	}
	in["newer"] = []any{"B", "C"}
	// Each prior native destroy must already have been confirmed in the DB
	// before the next distinct native action is dispatched.
	f.n.tool = func(ctx context.Context, cmd string, args ...string) (string, error) {
		if cmd == vmZFS && len(args) == 2 {
			switch strings.Join(args, " ") {
			case ancestorCommand("destroy", "B"):
				f.checkRow("C", false)
				f.checkRow("B", true)
			case ancestorCommand("rollback", "A"):
				f.checkRow("B", false)
				f.checkRow("A", true)
			}
		}
		return f.run(ctx, cmd, args...)
	}
	r, e := f.apply("revert", in)
	if e != nil {
		t.Fatal(e)
	}
	checkZFSAncestorDone(t, f, r)
}

// Interrupt after the actual C destroy and before the registry update.
// A subsequent call reconstructs its plan from the persisted journal.
func interruptZFSAncestor(t *testing.T, f *vmFSSnapshotFixture, in map[string]any) string {
	t.Helper()
	keys := f.keys("revert", in)
	v, e := f.n.ManageVersion(t.Context(), ancestorAction, keys[0], in)
	if e != nil {
		t.Fatal(e)
	}
	f.n.tool = func(ctx context.Context, cmd string, a ...string) (string, error) {
		out, e := f.run(ctx, cmd, a...)
		if e == nil && cmd == vmZFS && slices.Equal(a, []string{"destroy", fsSnapshotPool + "@C"}) {
			return "", errors.New("transport lost after native destroy")
		}
		return out, e
	}
	if _, e = f.n.Manage(WithGrant(t.Context(), ancestorAction, keys), ancestorAction, in, v); e == nil {
		t.Fatal("interrupted run returned success")
	}
	f.n.tool = f.run
	if !slices.Equal(f.mutations, []string{ancestorCommand("destroy", "C")}) || !slices.Equal(f.snapshots, []string{"P", "A", "B"}) {
		t.Fatal("interruption at wrong native boundary", f.mutations, f.snapshots)
	}
	f.checkRow("C", true)
	journal := f.n.vmPath("/etc/libvirt/qemu/snapshotdb/test/.unraid-cli-zfs-revert.json")
	if st, e := os.Stat(journal); e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		t.Fatal("missing durable private journal", e)
	}
	return v
}

func TestVMFSSnapshotZFSAncestorRecovery(t *testing.T) {
	f, in := newZFSAncestorFixture(t)
	old := interruptZFSAncestor(t, f, in)
	f.n = NativeVMs{root: f.n.root, tool: f.run}
	keys := f.keys("revert", in)
	if _, e := f.n.Manage(WithGrant(t.Context(), ancestorAction, keys), ancestorAction, in, old); e == nil {
		t.Fatal("stale plan accepted")
	}
	in["newer"] = []any{"B"}
	if _, e := f.apply("revert", in); e == nil {
		t.Fatal("recovery omitted already-destroyed C")
	}
	in["newer"] = []any{"C", "B"}
	keys = f.keys("revert", in)
	generation, e := f.n.ManageVersion(t.Context(), ancestorAction, keys[0], in)
	if e != nil || generation == old {
		t.Fatal("resume preflight", e)
	}
	i := slices.Index(keys, "snapshot:"+testDomain+"/C")
	if i < 0 {
		t.Fatal("missing retired point in recovery grant")
	}
	depleted := slices.Delete(slices.Clone(keys), i, i+1)
	if _, e = f.n.Manage(WithGrant(t.Context(), ancestorAction, depleted), ancestorAction, in, generation); e == nil {
		t.Fatal("resumed without C grant")
	}
	if len(f.mutations) != 1 {
		t.Fatal("failed retries dispatched", f.mutations)
	}
	r, e := f.n.Manage(WithGrant(t.Context(), ancestorAction, keys), ancestorAction, in, generation)
	if e != nil {
		t.Fatal("resume", e)
	}
	checkZFSAncestorDone(t, f, r)
}

func TestVMFSSnapshotZFSAncestorRefusesDrift(t *testing.T) {
	for _, stage := range []string{"initial", "interrupted"} {
		for _, change := range []string{"hold", "clone", "same-name replacement", "unregistered B", "new snapshot"} {
			t.Run(stage+"/"+change, func(t *testing.T) {
				f, in := newZFSAncestorFixture(t)
				if stage == "interrupted" {
					interruptZFSAncestor(t, f, in)
				}
				switch change {
				case "unregistered B":
					path, rows, _, e := f.n.externalDB("test")
					if e != nil {
						t.Fatal(e)
					}
					delete(rows, "B")
					data, e := json.Marshal(rows)
					if e != nil {
						t.Fatal(e)
					}
					if e = os.WriteFile(path, data, 0600); e != nil {
						t.Fatal(e)
					}
				case "new snapshot":
					if _, e := f.run(t.Context(), vmZFS, "snapshot", fsSnapshotPool+"@Unlisted"); e != nil {
						t.Fatal(e)
					}
				default:
					// Change only B's identity or hold/clone fields in ZFS's
					// native inventory. Preserve field count and ordering.
					f.n.tool = func(ctx context.Context, cmd string, a ...string) (string, error) {
						answer, e := f.run(ctx, cmd, a...)
						if e != nil || cmd != vmZFS || a[0] != "list" || !slices.Contains(a, "snapshot") {
							return answer, e
						}
						lines := strings.Split(answer, "\n")
						for i, line := range lines {
							parts := strings.Split(line, "\t")
							if parts[0] != fsSnapshotPool+"@B" {
								continue
							}
							switch change {
							case "hold":
								parts[4] = "1"
							case "clone":
								parts[5] = "tank/other/clone"
							default:
								parts[1] = "9001"
							}
							lines[i] = strings.Join(parts, "\t")
						}
						return strings.Join(lines, "\n"), nil
					}
				}
				before := slices.Clone(f.mutations)
				if _, e := f.apply("revert", in); e == nil || !slices.Equal(before, f.mutations) {
					t.Fatal("drift allowed rollback", e, f.mutations)
				}
				f.checkRow("A", true)
			})
		}
	}
}

func TestVMFSSnapshotZFSAncestorResumeBetweenNewerPoints(t *testing.T) {
	f, in := newZFSAncestorFixture(t)
	// C has already left the native and WebGUI inventories. Fail B before
	// it reaches ZFS, as when a command cannot be dispatched after restart.
	f.n.tool = func(ctx context.Context, cmd string, a ...string) (string, error) {
		if cmd == vmZFS && slices.Equal(a, []string{"destroy", fsSnapshotPool + "@B"}) {
			f.checkRow("C", false)
			f.checkRow("B", true)
			return "", errors.New("command unavailable")
		}
		return f.run(ctx, cmd, a...)
	}
	if _, err := f.apply("revert", in); err == nil {
		t.Fatal("interrupted ancestor completed")
	}
	if !slices.Equal(f.mutations, []string{ancestorCommand("destroy", "C")}) || !slices.Equal(f.snapshots, []string{"P", "A", "B"}) {
		t.Fatal("unexpected partial effects", f.mutations, f.snapshots)
	}
	f.n = NativeVMs{root: f.n.root, tool: f.run}
	in["newer"] = []any{"B"}
	if _, err := f.apply("revert", in); err == nil {
		t.Fatal("partial request reused longer journal")
	}
	if len(f.mutations) != 1 {
		t.Fatal("reduced request reached ZFS", f.mutations)
	}
	in["newer"] = []any{"C", "B"}
	r, err := f.apply("revert", in)
	if err != nil {
		t.Fatal("resume after C committed", err)
	}
	checkZFSAncestorDone(t, f, r)
}
