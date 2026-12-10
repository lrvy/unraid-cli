package adapters

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
)

type toolReply struct {
	argv  []string
	reply string
	err   error
}

func mockTool(t *testing.T, script ...toolReply) nativeTool {
	t.Helper()
	i := 0
	t.Cleanup(func() {
		if i != len(script) {
			t.Errorf("expected %d native calls, got %d", len(script), i)
		}
	})
	return func(ctx context.Context, path string, args ...string) (string, error) {
		t.Helper()
		if i >= len(script) || !slices.Equal(append([]string{path}, args...), script[i].argv) {
			t.Fatal("unexpected native argv")
		}
		r := script[i]
		i++
		return r.reply, r.err
	}
}
func TestStorageNativeDispatch(t *testing.T) {
	ini := filepath.Join(t.TempDir(), "disks.ini")
	fixtureFile(t, ini, "[disk1]\nid=\"serial-a\"\ndevice=\"sdb\"\n[disk2]\nid=\"serial-b\"\ndevice=\"sdc\"\n")
	n := NativeStorage{disksINI: ini, tool: mockTool(t, toolReply{[]string{"/usr/sbin/smartctl", "-j", "-a", "/dev/sdb"}, `{"smart_status":{"passed":true}}`, nil}, toolReply{[]string{mdcmd, "pool", "maintenance", "start", "sdb"}, "task-42", nil})}
	ctx := t.Context()
	if _, e := n.Maintenance(ctx, "serial-a", true); e == nil {
		t.Fatal("native writer accepted missing grant")
	}
	if _, e := n.Maintenance(WithGrant(ctx, "storage.pool.maintenance.start", []string{"disk:serial-b"}), "serial-a", true); e == nil {
		t.Fatal("used another disk grant")
	}
	list, e := n.Disks(ctx, "serial-a")
	if e != nil || len(list.Items) != 1 || list.Items[0].ID != "serial-a" || string(list.Items[0].SMART) != `{"smart_status":{"passed":true}}` {
		t.Fatal("missing scoped SMART report")
	}
	ref, e := n.Maintenance(WithGrant(ctx, "storage.pool.maintenance.start", []string{"disk:serial-a"}), "serial-a", true)
	if e != nil || ref.Ref != "task-42" {
		t.Fatal("did not return native task id")
	}
}
func TestSnapshotNativeDispatch(t *testing.T) {
	const id = "16a6a30a-aaae-4573-bdf6-f9ff328c7c7d"
	const name = "before change"
	n := NativeVMs{tool: mockTool(t, toolReply{[]string{virsh, "domuuid", id}, id, nil}, toolReply{[]string{virsh, "dumpxml", id}, "<domain/>", nil}, toolReply{[]string{virsh, "domstate", id}, "running", nil}, toolReply{[]string{virsh, "snapshot-create-as", id, name}, "Created snapshot", nil}, toolReply{[]string{virsh, "snapshot-list", id, "--name"}, "older\n" + name, nil})}
	ctx := WithGrant(t.Context(), "vm.snapshot.create", []string{"vm:" + id})
	ref, e := n.Snapshot(ctx, id, name)
	if e != nil || ref.Ref != name {
		t.Fatal("snapshot missing from readback")
	}
}
func TestNativeUPS(t *testing.T) {
	absent := NativeHardware{tool: mockTool(t, toolReply{[]string{"/usr/bin/upsc", "-l", "localhost"}, "", errors.New("missing simulated binary")})}
	u, e := absent.UPS(t.Context())
	if e != nil || u.Available || u.Reason == "" {
		t.Fatal("absence must be an observation, not an error")
	}
	present := NativeHardware{tool: mockTool(t, toolReply{[]string{"/usr/bin/upsc", "-l", "localhost"}, "desk", nil}, toolReply{[]string{"/usr/bin/upsc", "desk@localhost"}, "ups.status: OL\nbattery.charge: 100", nil})}
	u, e = present.UPS(t.Context())
	if e != nil || !u.Available || u.Values["ups.status"] != "OL" {
		t.Fatal("missing UPS telemetry")
	}
}
