package adapters

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDiskSpin(t *testing.T) {
	for _, down := range []bool{false, true} {
		dir := t.TempDir()
		n := NativeStorage{arrayINI: filepath.Join(dir, "var.ini"), disksINI: filepath.Join(dir, "disks.ini"), diskAdminRoot: dir}
		fixtureFile(t, n.arrayINI, "fsState=Started\nmdState=STARTED\n")
		prev, next, action, cmd := "1", "0", "storage.disk.spinup", "cmdSpinup=disk1"
		if down {
			prev, next, action, cmd = "0", "1", "storage.disk.spindown", "cmdSpindown=disk1"
		}
		disk := func(state string) { fixtureFile(t, n.disksINI, readyDisk+"spundown="+state+"\n") }
		disk(prev)
		var dispatches int
		n.tool = func(ctx context.Context, path string, args ...string) (string, error) {
			if path != emcmd || !slices.Equal(args, []string{cmd}) {
				t.Fatal("wrong native selector")
			}
			dispatches++
			disk(next)
			return "", nil
		}
		if _, err := n.Spin(WithGrant(t.Context(), action, []string{"disk:other"}), "serial-1", down); err == nil {
			t.Fatal("accepted sibling grant")
		}
		ctx := WithGrant(t.Context(), action, []string{"disk:serial-1"})
		before, err := n.SpinVersion(ctx, "disk:serial-1")
		if err != nil {
			t.Fatal(err)
		}
		got, err := n.Spin(ctx, "serial-1", down)
		after, errAfter := n.SpinVersion(ctx, "disk:serial-1")
		if err != nil || errAfter != nil || got.Ref != after || before == after || dispatches != 1 {
			t.Fatal("missing power transition")
		}
		disk("unknown")
		if _, err := n.Spin(ctx, "serial-1", down); err == nil || dispatches != 1 {
			t.Fatal("dispatched with unknown power state")
		}
	}
}

func TestUnassignedDiskPower(t *testing.T) {
	root := t.TempDir()
	n := NativeStorage{arrayINI: filepath.Join(root, "var.ini"), disksINI: filepath.Join(root, "disks.ini"), diskAdminRoot: root}
	fixtureFile(t, n.arrayINI, "fsState=Started\nmdState=STARTED\n")
	const device = "[dev5]\nname=dev5\nid=spare\ndevice=sda\nspundown=0\n"
	const assigned = "[disk1]\nname=disk1\ntype=Data\nid=sibling\ndevice=sdb\nspundown=0\nstatus=DISK_OK\n"
	path := n.adminPath("/var/local/emhttp/devs.ini")
	fixtureFile(t, n.disksINI, assigned)
	fixtureFile(t, path, device)
	ctx := WithGrant(t.Context(), "storage.disk.spindown", []string{"disk:spare"})
	var calls int
	n.tool = func(_ context.Context, pathName string, args ...string) (string, error) {
		if pathName != emcmd || !slices.Equal(args, []string{"cmdSpindown=dev5"}) {
			t.Fatal("selected wrong native device", args)
		}
		calls++
		fixtureFile(t, path, strings.Replace(device, "spundown=0", "spundown=1", 1))
		return "", nil
	}
	done, err := n.Spin(ctx, "spare", true)
	version, ve := n.SpinVersion(ctx, "disk:spare")
	if err != nil || ve != nil || done.Ref != version || calls != 1 {
		t.Fatalf("unassigned standby result %+v errors %v %v calls %d", done, err, ve, calls)
	}
	if _, err := n.Spin(ctx, "spare", true); err != nil || calls != 1 {
		t.Fatal("repeated standby dispatched again")
	}
	for _, tc := range []struct{ name, slots, devs string }{
		{"same_device", strings.Replace(assigned, "sdb", "sda", 1), device},
		{"same_id", strings.Replace(assigned, "sibling", "spare", 1), device},
		{"saved_assignment", assigned + "idSb=spare\n", device},
		{"selector_collision", assigned + "[dev5]\nname=dev5\ntype=Cache\nid=sibling2\ndevice=sdc\n", device},
		{"unassigned_alias", assigned, device + "[dev6]\nname=dev6\nid=other\ndevice=sda\nspundown=0\n"},
		{"wrong_name", assigned, strings.Replace(device, "name=dev5", "name=disk1", 1)},
		{"non_device_selector", assigned, strings.ReplaceAll(device, "dev5", "parity")},
		{"protected_boot", assigned, device + "bootPool=dedicated\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixtureFile(t, n.disksINI, tc.slots)
			fixtureFile(t, path, tc.devs)
			if _, err := n.Spin(ctx, "spare", true); err == nil || calls != 1 {
				t.Fatal("ambiguous or protected target dispatched")
			}
		})
	}
}
