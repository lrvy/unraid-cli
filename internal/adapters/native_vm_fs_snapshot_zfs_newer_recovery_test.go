package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestVMFSSnapshotZFSResumeAfterLastNativeDestroy(t *testing.T) {
	f := newVMFSSnapshot(t)
	for _, name := range []string{"Origin", "Middle", "Latest"} {
		if _, err := f.apply("create", vmFSInput(name)); err != nil {
			t.Fatal(name, err)
		}
		vmWriteFile(t, f.n, fsSnapshotDir+"/vda.raw", name)
	}
	dbPath, _, _, err := f.n.externalDB("test")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(dbPath, 0640); err != nil {
		t.Fatal(err)
	}
	in := vmFSInput("Origin")
	in["newer"] = []any{"Middle", "Latest"}
	f.n.tool = func(ctx context.Context, program string, args ...string) (string, error) {
		result, err := f.run(ctx, program, args...)
		if err == nil && program == vmZFS && slices.Equal(args, []string{"destroy", fsSnapshotPool + "@Origin"}) {
			return "", errors.New("connection lost after the native destroy")
		}
		return result, err
	}
	if _, err := f.apply("revert", in); err == nil {
		t.Fatal("lost native acknowledgement produced a success receipt")
	}
	if len(f.snapshots) != 0 {
		t.Fatal("original snapshot still present", f.snapshots)
	}
	f.checkRow("Origin", true)
	f.checkRow("Middle", false)
	f.checkRow("Latest", false)

	// Simulate a fresh adapter without any in-memory history of the mutation.
	restarted := NativeVMs{root: f.n.root, tool: f.run}
	const action = "vm.external_snapshot.revert"
	keys := f.keys("revert", in)
	version, err := restarted.ManageVersion(t.Context(), action, keys[0], in)
	if err != nil {
		t.Fatal("could not prepare recovery", err)
	}
	reduced := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return key == "snapshot:"+testDomain+"/Middle" })
	f.mutations = nil
	if _, err = restarted.Manage(WithGrant(t.Context(), action, reduced), action, in, version); err == nil {
		t.Fatal("a completed newer snapshot lost its authorization requirement")
	}
	f.checkRow("Origin", true)
	result, err := restarted.Manage(WithGrant(t.Context(), action, keys), action, in, version)
	if err != nil || result.Values["newer_retired"] != "2" || result.Ref != "Origin" {
		t.Fatal("resume", result, err)
	}
	if len(f.mutations) != 0 {
		t.Fatal("replayed an acknowledged native change", f.mutations)
	}
	f.checkRow("Origin", false)
	st, err := os.Stat(dbPath)
	if err != nil || st.Mode().Perm() != 0640 {
		t.Fatal("registry permissions changed", err)
	}
	body, err := os.ReadFile(f.n.vmPath(filepath.Join(fsSnapshotDir, "vda.raw")))
	if err != nil || string(body) != "checkpoint data for vda" {
		t.Fatal("restored disk lost across recovery", err)
	}
}
