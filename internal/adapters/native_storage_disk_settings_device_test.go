package adapters

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

type deviceSettingsFixture struct {
	powerFixture
	n     NativeStorage
	rows  map[string]map[string]string
	state map[string]string
	calls int
	query url.Values
}

func newDeviceSettingsFixture(t *testing.T) *deviceSettingsFixture {
	t.Helper()
	root, n := smartFixture(t)
	f := &deviceSettingsFixture{
		powerFixture: root, n: n,
		rows: map[string]map[string]string{
			"disk1":  {"name": "disk1", "idx": "1", "id": "array-a", "device": "sdb", "type": "Data", "status": "DISK_OK", "fsType": "btrfs", "fsStatus": "Unmounted", "spindownDelay": "0", "comment": "first", "warning": "70", "critical": "90"},
			"cache":  {"name": "cache", "idx": "31", "id": "cache-a", "device": "sdc", "type": "Cache", "status": "DISK_OK", "fsType": "zfs", "fsStatus": "Unmounted", "slots": "2", "fsWidth": "2", "fsGroups": "0", "fsProfile": "mirror", "autotrim": "off", "shareEnabled": "yes"},
			"cache2": {"name": "cache2", "idx": "32", "id": "cache-b", "device": "sdd", "type": "Cache", "status": "DISK_OK"},
		},
		state: map[string]string{"mdState": "STOPPED", "fsState": "Stopped", "spinupGroups": "yes"},
	}
	f.sync()
	f.put("/proc/self/mountinfo", "1 0 0:1 / / rw - rootfs rootfs rw")
	f.n.tool = func(ctx context.Context, path string, args ...string) (string, error) {
		f.calls++
		if path != emcmd || len(args) != 1 {
			t.Fatalf("unexpected invocation of %s with %q", path, args)
		}
		form, err := url.ParseQuery(args[0])
		if err != nil || form.Get("changeDisk") != "apply" {
			t.Fatal("invalid emcmd form", err)
		}
		f.query = form
		for name, vals := range form {
			if name == "changeDisk" {
				continue
			}
			field, idx, ok := strings.Cut(name, ".")
			if !ok || len(vals) != 1 || !strings.HasPrefix(field, "disk") || len(field) <= 4 {
				t.Fatal("invalid native field", name)
			}
			field = strings.ToLower(field[4:5]) + field[5:]
			for _, r := range f.rows {
				if r["idx"] == idx {
					r[field] = vals[0]
				}
			}
		}
		f.sync()
		return "accepted", nil
	}
	return f
}

func (f *deviceSettingsFixture) sync() {
	format := func(rows map[string]map[string]string) string {
		var out strings.Builder
		for _, section := range slices.Sorted(maps.Keys(rows)) {
			if section != "" {
				fmt.Fprintf(&out, "[%s]\n", section)
			}
			for _, k := range slices.Sorted(maps.Keys(rows[section])) {
				fmt.Fprintf(&out, "%s=%q\n", k, rows[section][k])
			}
		}
		return out.String()
	}
	f.put("/var/local/emhttp/disks.ini", format(f.rows))
	f.put("/var/local/emhttp/var.ini", format(map[string]map[string]string{"": f.state}))
}

func TestNativePerDiskSettings(t *testing.T) {
	f := newDeviceSettingsFixture(t)
	ctx := powerGrant(t, perDiskSettings, "disk:array-a")
	input := map[string]any{"target": "array-a", "comment": "backup & data", "spindownDelay": "30", "warning": "81", "spinupGroup": "av"}
	version, err := f.n.DiskAdminVersion(ctx, perDiskSettings, "disk:array-a", input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.n.ChangeDiskAdmin(powerGrant(t, perDiskSettings, "host"), perDiskSettings, "disk:array-a", input); !errors.Is(err, ErrNotApplied) || f.calls != 0 {
		t.Fatalf("ungranted write: %v", err)
	}
	ref, err := f.n.ChangeDiskAdmin(ctx, perDiskSettings, "disk:array-a", input)
	if err != nil || ref.Ref == "" || ref.Values["comment"] != "backup & data" || f.query.Get("diskSpindownDelay.1") != "30" || f.query.Get("diskComment.1") != "backup & data" || f.calls != 1 {
		t.Fatalf("missing read-back: %+v %v %v", ref, err, f.query)
	}
	newVersion, err := f.n.DiskAdminVersion(ctx, perDiskSettings, "disk:array-a", input)
	if err != nil || newVersion == version {
		t.Fatal("configuration generation unchanged", err)
	}
	if _, err = f.n.ChangeDiskAdmin(ctx, perDiskSettings, "disk:array-a", input); err != nil || f.calls != 1 {
		t.Fatal("matching settings were redispatched", err)
	}
	input = map[string]any{"target": "array-a", "fsType": "luks:btrfs", "compression": "on"}
	if _, err = f.n.ChangeDiskAdmin(ctx, perDiskSettings, "disk:array-a", input); err != nil || f.rows["disk1"]["fsType"] != "luks:btrfs" || f.query.Get("diskCompression.1") != "on" {
		t.Fatal(err)
	}
	op, err := f.n.planDeviceSettings("disk:array-a", map[string]any{"target": "array-a", "comment": "stale"})
	if err != nil {
		t.Fatal(err)
	}
	f.rows["disk1"]["idx"] = "9"
	f.sync()
	if _, err := op.apply(ctx); !errors.Is(err, ErrNotApplied) || f.calls != 2 {
		t.Fatal("changed index reused", err)
	}
}

func poolSettingInput() map[string]any {
	return map[string]any{"target": "cache-a", "pool": "cache", "members": []any{"cache-b", "cache-a"}, "fsProfile": "raidz1", "fsWidth": "2", "autotrim": "on", "shareFloor": "1048576"}
}
func TestNativePerDiskSettingsPool(t *testing.T) {
	f := newDeviceSettingsFixture(t)
	in := poolSettingInput()
	keys := []string{"disk:cache-a", "disk:cache-b", "pool:cache"}
	ctx := WithGrant(t.Context(), perDiskSettings, keys)
	for _, key := range keys {
		if _, err := f.n.DiskAdminVersion(ctx, perDiskSettings, key, in); err != nil {
			t.Fatal(key, err)
		}
	}
	for _, scope := range [][]string{keys[:2], keys[1:], {"disk:cache-a"}} {
		if _, err := f.n.ChangeDiskAdmin(WithGrant(t.Context(), perDiskSettings, scope), perDiskSettings, keys[0], in); !errors.Is(err, ErrNotApplied) || f.calls != 0 {
			t.Fatal("incomplete grant accepted", scope, err)
		}
	}
	op, err := f.n.planDeviceSettings(keys[0], in)
	if err != nil {
		t.Fatal(err)
	}
	f.rows["cache2"]["device"] = "sdf"
	f.sync()
	if _, err := op.apply(ctx); !errors.Is(err, ErrNotApplied) || f.calls != 0 {
		t.Fatal("member drift accepted", err)
	}
	ref, err := f.n.ChangeDiskAdmin(ctx, perDiskSettings, keys[0], in)
	if err != nil || f.calls != 1 || ref.Values["fsProfile"] != "raidz1" || f.query.Get("diskFsWidth.31") != "2" || f.rows["cache2"]["fsProfile"] != "" {
		t.Fatalf("pool write: %+v %v", ref, err)
	}
	f.rows["cache"]["uuid"] = "existing"
	f.sync()
	if _, err := f.n.DiskAdminVersion(ctx, perDiskSettings, keys[0], in); !errors.Is(err, ErrNotApplied) {
		t.Fatal("existing multi-device pool allowed geometry change")
	}
}

func TestNativePerDiskSettingsGuards(t *testing.T) {
	for _, tc := range []struct {
		name   string
		pool   bool
		fields map[string]any
		alter  func(*deviceSettingsFixture)
	}{
		{"underdeclared pool", true, map[string]any{"members": []any{"cache-a"}}, nil},
		{"different pool", true, map[string]any{"pool": "other"}, nil},
		{"wrong target kind", false, map[string]any{"shareFloor": "0"}, nil},
		{"ungranted sibling", true, map[string]any{"members": []any{"cache-a", "cache-b", "unknown"}}, nil},
		{"array autotrim", false, map[string]any{"autotrim": "off"}, nil},
		{"unsafe comment", false, map[string]any{"comment": "line\nnext"}, nil},
		{"unsupported FS", false, map[string]any{"fsType": "reiserfs"}, nil},
		{"inverted thresholds", false, map[string]any{"warning": "95"}, nil},
		{"changed disk", false, map[string]any{"comment": "value"}, func(f *deviceSettingsFixture) { f.rows["disk1"]["idSb"] = "replaced" }},
		{"slot collision", false, map[string]any{"comment": "value"}, func(f *deviceSettingsFixture) { f.rows["cache"]["idx"] = "1" }},
		{"mounted data", false, map[string]any{"compression": "off"}, func(f *deviceSettingsFixture) { f.rows["disk1"]["fsStatus"] = "Mounted" }},
		{"mounted external md", false, map[string]any{"fsType": "ext4"}, func(f *deviceSettingsFixture) {
			f.put("/proc/self/mountinfo", "1 0 9:1 / /srv/archive rw - btrfs /dev/md1p1 rw")
		}},
		{"mounted physical partition", false, map[string]any{"compression": "off"}, func(f *deviceSettingsFixture) {
			f.put("/proc/self/mountinfo", "1 0 8:17 / /tmp/check rw - btrfs /dev/sdb1 rw")
		}},
		{"unsupported fs compression", false, map[string]any{"compression": "on"}, func(f *deviceSettingsFixture) { f.rows["disk1"]["fsType"] = "xfs" }},
		{"array started", false, map[string]any{"fsType": "zfs"}, func(f *deviceSettingsFixture) { f.state["fsState"] = "Started"; f.state["mdState"] = "STARTED" }},
		{"group disabled", false, map[string]any{"spinupGroup": "raid"}, func(f *deviceSettingsFixture) { f.state["spinupGroups"] = "no" }},
		{"boot pool", true, map[string]any{"shareFloor": "0"}, func(f *deviceSettingsFixture) { f.rows["cache"]["bootPool"] = "dedicated" }},
		{"mounted pool member", true, map[string]any{"autotrim": "off"}, func(f *deviceSettingsFixture) { f.rows["cache2"]["fsStatus"] = "Mounted" }},
		{"started pool floor", true, map[string]any{"shareFloor": "256"}, func(f *deviceSettingsFixture) { f.state["mdState"] = "STARTED" }},
		{"missing FS width", true, map[string]any{"fsProfile": "raidz3"}, nil},
		{"bad ZFS width", true, map[string]any{"fsWidth": "3"}, nil},
		{"invalid parity fs", false, map[string]any{"fsType": "zfs"}, func(f *deviceSettingsFixture) { f.rows["disk1"]["type"] = "Parity" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeviceSettingsFixture(t)
			in := map[string]any{"target": "array-a"}
			keys := []string{"disk:array-a"}
			if tc.pool {
				in = map[string]any{"target": "cache-a", "pool": "cache", "members": []any{"cache-a", "cache-b"}}
				keys = []string{"disk:cache-a", "disk:cache-b", "pool:cache"}
			}
			maps.Copy(in, tc.fields)
			if tc.alter != nil {
				tc.alter(f)
				f.sync()
			}
			ctx := WithGrant(t.Context(), perDiskSettings, keys)
			if _, err := f.n.DiskAdminVersion(ctx, perDiskSettings, keys[0], in); !errors.Is(err, ErrNotApplied) {
				t.Fatalf("invalid plan accepted: %v", err)
			}
			if _, err := f.n.ChangeDiskAdmin(ctx, perDiskSettings, keys[0], in); !errors.Is(err, ErrNotApplied) || f.calls != 0 {
				t.Fatalf("unexpected dispatch: %v", err)
			}
		})
	}
}

func TestNativePerDiskSettingsRequiresReadback(t *testing.T) {
	f := newDeviceSettingsFixture(t)
	f.n.tool = func(context.Context, string, ...string) (string, error) { f.calls++; return "ack", nil }
	ctx, cancel := context.WithTimeout(powerGrant(t, perDiskSettings, "disk:array-a"), 50*time.Millisecond)
	defer cancel()
	if ref, err := f.n.ChangeDiskAdmin(ctx, perDiskSettings, "disk:array-a", map[string]any{"target": "array-a", "comment": "different"}); err == nil || errors.Is(err, ErrNotApplied) || ref.Ref != "" || f.calls != 1 {
		t.Fatal("accepted dispatch without emhttp readback", ref, err)
	}
}

func TestNativePerDiskSettingsPoolFilesystemSwitch(t *testing.T) {
	f := newDeviceSettingsFixture(t)
	in := map[string]any{"target": "cache-a", "pool": "cache", "members": []any{"cache-b", "cache-a"}, "fsType": "luks:btrfs"}
	keys := []string{"disk:cache-a", "disk:cache-b", "pool:cache"}
	ctx := WithGrant(t.Context(), perDiskSettings, keys)
	ref, err := f.n.ChangeDiskAdmin(ctx, perDiskSettings, keys[0], in)
	if err != nil || ref.Values["fsType"] != "luks:btrfs" || ref.Values["fsProfile"] != "raid1" || ref.Values["fsWidth"] != "2" || f.calls != 1 {
		t.Fatal("filesystem change lost DeviceInfo layout defaults", ref, err)
	}
	in["fsType"] = "zfs"
	in["fsProfile"] = ""
	ref, err = f.n.ChangeDiskAdmin(ctx, perDiskSettings, keys[0], in)
	if err != nil || ref.Values["fsProfile"] != "" || f.query.Get("diskFsWidth.31") != "1" || f.calls != 2 {
		t.Fatal("explicit stripe profile overridden", ref, err)
	}
}

func TestNativePerDiskSettingsSubpool(t *testing.T) {
	f := newDeviceSettingsFixture(t)
	f.rows["cache~log"] = map[string]string{"name": "cache~log", "idx": "33", "id": "log-a", "device": "sde", "type": "Cache", "fsGroups": "0", "slots": "2", "fsStatus": "Unmounted", "fsWidth": "2"}
	f.rows["cache~log2"] = map[string]string{"name": "cache~log2", "idx": "34", "id": "log-b", "device": "sdf", "type": "Cache"}
	f.sync()
	members := []any{"cache-a", "cache-b", "log-a", "log-b"}
	in := map[string]any{"target": "log-a", "pool": "cache", "members": members, "fsProfile": "mirror", "fsWidth": "2"}
	keys := []string{"disk:cache-a", "disk:cache-b", "disk:log-a", "disk:log-b", "pool:cache"}
	ctx := WithGrant(t.Context(), perDiskSettings, keys)
	ref, err := f.n.ChangeDiskAdmin(ctx, perDiskSettings, "disk:log-a", in)
	if err != nil || ref.Values["fsProfile"] != "mirror" || f.query.Get("diskFsProfile.33") != "mirror" {
		t.Fatal("subpool profile", ref, err)
	}
	in["fsProfile"] = "raidz1"
	if _, err := f.n.DiskAdminVersion(ctx, perDiskSettings, keys[0], in); !errors.Is(err, ErrNotApplied) {
		t.Fatal("log subpool accepted RAIDZ")
	}
	in = map[string]any{"target": "cache-a", "pool": "cache", "members": members, "fsType": "btrfs"}
	if _, err := f.n.DiskAdminVersion(ctx, perDiskSettings, keys[0], in); !errors.Is(err, ErrNotApplied) {
		t.Fatal("root filesystem of a pool with existing subpools was mutable")
	}
}

func TestNativePerDiskSettingsRejectsStaleExpectedVersion(t *testing.T) {
	f := newDeviceSettingsFixture(t)
	const key = "disk:array-a"
	ctx := powerGrant(t, perDiskSettings, key)
	in := map[string]any{"target": "array-a", "comment": "planned value"}
	version, err := f.n.DiskAdminVersion(ctx, perDiskSettings, key, in)
	if err != nil {
		t.Fatal(err)
	}
	f.rows["disk1"]["comment"] = "changed in WebGUI"
	f.sync()
	_, err = f.n.ChangeDiskAdmin(ctx, perDiskSettings, key, in, version)
	if !errors.Is(err, ErrNotApplied) || f.calls != 0 || f.rows["disk1"]["comment"] != "changed in WebGUI" {
		t.Fatalf("stale plan reached emcmd: %v, calls %d", err, f.calls)
	}
}
