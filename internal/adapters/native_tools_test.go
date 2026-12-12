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
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ini := filepath.Join(root, "disks.ini")
	fixtureFile(t, ini, "[disk1]\nid=\"serial-a\"\ndevice=\"sdb\"\n[disk2]\nid=\"serial-b\"\ndevice=\"sdc\"\n")
	n := NativeStorage{diskAdminRoot: root, disksINI: ini, tool: mockTool(t, toolReply{[]string{"/usr/sbin/smartctl", "-j", "-n", "standby,0", "-a", "/dev/sdb"}, `{"smart_status":{"passed":true}}`, nil})}
	ctx := t.Context()
	list, e := n.Disks(ctx, "serial-a")
	if e != nil || len(list.Items) != 1 || list.Items[0].ID != "serial-a" || string(list.Items[0].SMART) != `{"smart_status":{"passed":true}}` {
		t.Fatal("missing scoped SMART report")
	}

}
func TestArrayNativeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, action, arg string
		from, to          string
		want              string
		start             bool
	}{
		{"start", "storage.array.start", "cmdStart=Start&startState=STOPPED",
			"mdState=\"STOPPED\"\nfsState=\"Stopped\"\nconfigValid=\"yes\"\n",
			"mdState=\"STARTED\"\nfsState=\"Started\"\n", "STARTED", true},
		{"stop", "storage.array.stop", "cmdStop=Stop&startState=STARTED",
			"mdState=\"STARTED\"\nfsState=\"Started\"\n",
			"mdState=\"STOPPED\"\nfsState=\"Stopped\"\n", "STOPPED", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "var.ini")
			const ready = "mdNumMissing=0\nmdNumInvalid=0\nmdNumDisabled=0\nsbClean=yes\nmdResyncAction=check P\nmdResync=0\nmdResyncPos=0\nshareMoverActive=no\nstartMode=Normal\n"
			fixtureFile(t, path, tc.from+ready)
			disks := filepath.Join(filepath.Dir(path), "disks.ini")
			fixtureFile(t, disks, "[disk1]\ntype=Data\nid=serial-1\ndevice=sdb\nstatus=DISK_OK\nfsType=xfs\n")
			calls := 0
			n := NativeStorage{arrayINI: path, disksINI: disks, moverPID: filepath.Join(filepath.Dir(path), "mover.pid"), tool: func(_ context.Context, cmd string, args ...string) (string, error) {
				calls++
				if cmd != emcmd || !slices.Equal(args, []string{tc.arg}) {
					t.Fatalf("unexpected array command: %q %q", cmd, args)
				}
				fixtureFile(t, path, tc.to+ready)
				return "", nil
			}}
			if _, err := n.ChangeArray(t.Context(), tc.start); err == nil || calls != 0 {
				t.Fatal("dispatched without a grant")
			}
			ctx := WithGrant(t.Context(), tc.action, []string{"host"})
			for i := 0; i < 2; i++ {
				ref, err := n.ChangeArray(ctx, tc.start)
				if err != nil || ref.Ref != tc.want {
					t.Fatalf("missing native readback: %+v, %v", ref, err)
				}
			}
			if calls != 1 {
				t.Fatalf("dispatched %d times, want one", calls)
			}
		})
	}
}

func TestArrayRefusesUnsafeState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "var.ini")
	n := NativeStorage{arrayINI: path, tool: mockTool(t)}
	ctx := WithGrant(t.Context(), "storage.array.start", []string{"host"})

	fixtureFile(t, path, "mdState=\"STOPPED\"\nfsState=\"Stopping\"\nconfigValid=\"yes\"\n")
	if _, err := n.ChangeArray(ctx, true); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("started during filesystem shutdown: %v", err)
	}
	fixtureFile(t, path, "mdState=\"STOPPED\"\nfsState=\"Stopped\"\nconfigValid=\"invalid\"\n")
	if _, err := n.ChangeArray(ctx, true); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("started with invalid configuration: %v", err)
	}
}

func TestSnapshotNativeDispatch(t *testing.T) {
	const id = "16a6a30a-aaae-4573-bdf6-f9ff328c7c7d"
	const name = "before change"
	n := NativeVMs{tool: mockTool(t, toolReply{[]string{virsh, "dominfo", id}, "UUID: " + id, nil}, toolReply{[]string{virsh, "snapshot-list", id, "--name"}, "older", nil}, toolReply{[]string{virsh, "snapshot-create-as", id, name}, "Created snapshot", nil}, toolReply{[]string{virsh, "snapshot-list", id, "--name"}, "older\n" + name, nil})}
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
