package adapters

import (
	"context"
	"os/exec"
	"testing"
)

func TestVMExternalCrossBranchData(t *testing.T) {
	img, err := exec.LookPath("qemu-img")
	if err != nil {
		t.Skip("qemu-img unavailable")
	}
	f := newCheckpointFixture(t, img)
	f.n.tool = func(ctx context.Context, path string, args ...string) (string, error) {
		if path == qemuImg && args[0] == "create" {
			return f.qemu(args...)
		}
		return f.tool(ctx, path, args...)
	}
	success := func(op, name string, in map[string]any) {
		t.Helper()
		if _, err := f.call(op, name, in); err != nil {
			t.Fatalf("%s %s: %v", op, name, err)
		}
	}
	success("create", "First", nil)
	f.data("vda", 'A')
	f.data("vdb", 'B')
	success("create", "Left", nil)
	f.data("vda", 'L')
	f.data("vdb", 'l')
	success("revert", "Left", map[string]any{"branch": "Right"})
	if f.data("vda", 0) != 'A' || f.data("vdb", 0) != 'B' {
		t.Fatal("pivot did not start with checkpoint contents")
	}
	f.data("vda", 'R')
	f.data("vdb", 'r')
	in := map[string]any{"branch": "Fresh"}
	if _, err := f.call("revert", "Left", in); err == nil {
		t.Fatal("omitted departing branch accepted")
	}
	in["newer"] = []any{"Right"}
	success("revert", "Left", in)
	if f.data("vda", 0) != 'A' || f.data("vdb", 0) != 'B' {
		t.Fatal("detached checkpoint changed")
	}
	view, err := f.n.ExternalSnapshots(t.Context(), testDomain)
	if err != nil || view.Values["count"] != "4" {
		t.Fatal(view, err)
	}
}
