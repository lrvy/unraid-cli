package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type storageLayoutFixture struct {
	t      *testing.T
	n      NativeStorage
	state  map[string]string
	rows   map[string]map[string]string
	expect url.Values
	update func()
	writes int
	sigs   map[string]bool
}

func newStorageLayout(t *testing.T) *storageLayoutFixture {
	base, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	f := &storageLayoutFixture{t: t, state: map[string]string{"fsState": "Stopped", "mdState": "STOPPED", "configValid": "yes", "mdNumDisabled": "0", "mdNumMissing": "0", "mdNumInvalid": "0", "reservedNames": "user,user0,mirror,raidz", "MAX_CACHESZ": "8", "mdResync": "0", "mdResyncPos": "0", "mdResyncAction": "check", "startMode": "Normal"}, rows: map[string]map[string]string{}, sigs: map[string]bool{}}
	f.n = NativeStorage{diskAdminRoot: base, arrayINI: filepath.Join(base, "var.ini"), disksINI: filepath.Join(base, "disks.ini"), tool: f.run}
	f.slot("flash", "Boot", 30, "flash-protected", "sdx")
	f.slot("parity", "Parity", 0, "parity-id", "sda")
	f.slot("disk1", "Data", 1, "disk-a", "sdb")
	f.slot("disk2", "Data", 2, "disk-b", "sdc")
	f.slot("disk3", "Data", 3, "", "")
	f.slot("cache", "Cache", 31, "cache-a", "sdd")
	f.slot("cache2", "Cache", 32, "cache-b", "sde")
	f.write("/var/local/emhttp/devs.ini", "[dev1]\nid=\"available\"\ndevice=\"sdf\"\n")
	f.write("/boot/config/super.dat", "array-generation-one")
	f.write("/boot/config/shares/media.cfg", "shareComment=keep")
	f.write("/proc/self/mountinfo", "1 0 0:1 / / rw - rootfs rootfs rw\n")
	for i, pair := range [][2]string{{"sda", "parity-id"}, {"sdb", "disk-a"}, {"sdc", "disk-b"}, {"sdd", "cache-a"}, {"sde", "cache-b"}, {"sdf", "available"}, {"sdx", "flash-protected"}} {
		no := fmt.Sprintf("8:%d", i*16)
		f.write("/sys/class/block/"+pair[0]+"/dev", no)
		f.write("/sys/class/block/"+pair[0]+"/diskseq", strconv.Itoa(i+100))
		f.write("/run/udev/data/b"+no, "E:ID_SERIAL="+pair[1]+"\n")
	}
	return f
}
func (f *storageLayoutFixture) write(path, data string) {
	f.t.Helper()
	p := f.n.adminPath(path)
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		f.t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(data), 0600); e != nil {
		f.t.Fatal(e)
	}
}
func (f *storageLayoutFixture) slot(name, kind string, idx int, id, dev string) {
	s := "DISK_OK"
	if id == "" {
		s = "DISK_NP"
	}
	f.rows[name] = map[string]string{"name": name, "type": kind, "idx": strconv.Itoa(idx), "id": id, "idSb": id, "device": dev, "status": s, "fsType": "xfs", "fsStatus": "Unmounted", "bootPool": "no"}
}
func storeLayoutINI(m map[string]string) string {
	var out strings.Builder
	for _, k := range slices.Sorted(maps.Keys(m)) {
		fmt.Fprintf(&out, "%s=\"%s\"\n", k, m[k])
	}
	return out.String()
}
func (f *storageLayoutFixture) save() {
	f.t.Helper()
	if e := os.WriteFile(f.n.arrayINI, []byte(storeLayoutINI(f.state)), 0600); e != nil {
		f.t.Fatal(e)
	}
	var data strings.Builder
	for _, name := range slices.Sorted(maps.Keys(f.rows)) {
		fmt.Fprintf(&data, "[%s]\n%s", name, storeLayoutINI(f.rows[name]))
	}
	if e := os.WriteFile(f.n.disksINI, []byte(data.String()), 0600); e != nil {
		f.t.Fatal(e)
	}
	// emhttpd keeps the saved assignments in disk.cfg as diskIdSlot.<idx>.
	var cfg strings.Builder
	for _, name := range slices.Sorted(maps.Keys(f.rows)) {
		row := f.rows[name]
		id := row["id"]
		if id == "" {
			id = "-"
		}
		fmt.Fprintf(&cfg, "diskIdSlot.%s=\"%s\"\n", row["idx"], id)
	}
	if e := os.WriteFile(filepath.Join(filepath.Dir(f.n.arrayINI), "..", "config", "disk.cfg"), []byte(cfg.String()), 0600); e != nil {
		// the fixture root is <tmp>/var.ini; map to <tmp>/boot/config/disk.cfg
		if e2 := os.MkdirAll(filepath.Join(filepath.Dir(f.n.arrayINI), "boot", "config"), 0700); e2 != nil {
			f.t.Fatal(e2)
		}
		if e2 := os.WriteFile(filepath.Join(filepath.Dir(f.n.arrayINI), "boot", "config", "disk.cfg"), []byte(cfg.String()), 0600); e2 != nil {
			f.t.Fatal(e2)
		}
	}
}
func (f *storageLayoutFixture) run(ctx context.Context, p string, args ...string) (string, error) {
	f.t.Helper()
	switch p {
	case emcmd:
		if !slices.Equal(args, []string{f.expect.Encode()}) {
			f.t.Fatalf("unexpected native form %q expected %q", args, f.expect.Encode())
		}
		f.writes++
		f.update()
		f.save()
		return "", nil
	case mdcmd:
		if !slices.Equal(args, []string{"status"}) {
			f.t.Fatal(args)
		}
		return storeLayoutINI(f.state), nil
	case "/bin/lsblk":
		dev := args[len(args)-1]
		if !slices.Equal(args, []string{"--json", "--paths", "--output", "NAME,TYPE,MAJ:MIN,MOUNTPOINTS", dev}) {
			f.t.Fatal(args)
		}
		return fmt.Sprintf(`{"blockdevices":[{"name":"%s","type":"disk","maj:min":"8:16","mountpoints":[null]}]}`, dev), nil
	case "/sbin/wipefs":
		dev := args[len(args)-1]
		if !slices.Equal(args, []string{"--no-act", "--json", "--output", "DEVICE,OFFSET,TYPE", dev}) {
			f.t.Fatal(args)
		}
		if f.sigs[dev] {
			return fmt.Sprintf(`{"signatures":[{"device":"%s","offset":"0x100","type":"xfs"}]}`, dev), nil
		}
		return `{"signatures":[]}`, nil
	}
	f.t.Fatalf("unexpected native binary %s", p)
	return "", nil
}

func fixtureTopologyOperations() []string {
	return strings.Fields("storage.array.maintenance_mode.start storage.array.new_config storage.disk.slot.assign storage.disk.slot.unassign storage.disk.format storage.disk.clear storage.disk.rebuild.start storage.disk.rebuild.cancel storage.disk.wipe storage.pool.create storage.pool.remove storage.pool.erase storage.pool.disk.assign storage.pool.disk.unassign")
}
func setMemberInput(in map[string]any, ids ...string) {
	items := []any{}
	for _, id := range ids {
		items = append(items, id)
	}
	in["members"] = items
}
func (f *storageLayoutFixture) prepare(action string) map[string]any {
	in := map[string]any{"confirm": true}
	f.expect = url.Values{}
	array := []string{"disk-a", "disk-b", "parity-id"}
	all := append(slices.Clone(array), "cache-a", "cache-b")
	switch action {
	case "storage.array.maintenance_mode.start":
		setMemberInput(in, all...)
		f.expect = url.Values{"cmdStart": {"Start"}, "startMode": {"Maintenance"}, "startState": {"STOPPED"}}
		f.update = func() {
			f.state["fsState"] = "Started"
			f.state["mdState"] = "STARTED"
			f.state["startMode"] = "Maintenance"
		}
	case "storage.array.new_config":
		in["preserve_array"] = false
		in["preserve_pools"] = true
		setMemberInput(in, all...)
		f.expect = url.Values{"cmdInit": {"Apply"}, "preserveCache": {"yes"}}
		f.update = func() {
			f.state["mdState"] = "NEW_ARRAY"
			for _, k := range []string{"disk1", "disk2", "parity"} {
				f.rows[k]["id"] = ""
				f.rows[k]["idSb"] = ""
				f.rows[k]["device"] = ""
			}
			f.write("/boot/config/super.dat", "new-generation")
		}
	case "storage.disk.slot.assign", "storage.pool.disk.assign":
		in["target"] = "available"
		slot := "disk3"
		in["slot"] = slot
		setMemberInput(in, "available")
		if strings.HasPrefix(action, "storage.pool.") {
			f.slot("cache3", "Cache", 33, "", "")
			slot = "cache3"
			in["target"] = "cache"
			in["slot"] = float64(3)
			in["disk"] = "available"
			setMemberInput(in, "available", "cache-a", "cache-b")
		}
		f.expect = url.Values{"changeDevice": {"apply"}, "slotId." + f.rows[slot]["idx"]: {"available"}}
		f.update = func() { f.rows[slot]["id"] = "available"; f.rows[slot]["device"] = "sdf" }
	case "storage.disk.slot.unassign", "storage.pool.disk.unassign":
		slot := "disk1"
		in["slot"] = slot
		in["target"] = "disk-a"
		setMemberInput(in, "disk-a")
		if strings.HasPrefix(action, "storage.pool.") {
			slot = "cache2"
			in["target"] = "cache"
			in["slot"] = float64(2)
			in["disk"] = "cache-b"
			setMemberInput(in, "cache-a", "cache-b")
		}
		f.expect = url.Values{"changeDevice": {"apply"}, "slotId." + f.rows[slot]["idx"]: {""}}
		f.update = func() { f.rows[slot]["id"] = ""; f.rows[slot]["device"] = "" }
	case "storage.pool.create":
		in["target"] = "fast"
		in["slots"] = float64(2)
		setMemberInput(in)
		f.expect = url.Values{"changeSlots": {"apply"}, "poolName": {"fast"}, "poolSlots": {"2"}}
		f.update = func() { f.slot("fast", "Cache", 40, "", ""); f.slot("fast2", "Cache", 41, "", "") }
	case "storage.pool.remove":
		f.slot("fast", "Cache", 40, "", "")
		in["target"] = "fast"
		setMemberInput(in)
		f.expect = url.Values{"changeSlots": {"apply"}, "poolName": {"fast"}, "poolSlots": {"0"}}
		f.update = func() { delete(f.rows, "fast") }
	case "storage.disk.wipe", "storage.pool.erase":
		in["target"] = "disk-a"
		slot := "disk1"
		f.rows[slot]["status"] = "DISK_NEW"
		setMemberInput(in, "disk-a")
		f.sigs["/dev/sdb"] = true
		if action == "storage.pool.erase" {
			in["target"] = "cache"
			slot = "cache"
			setMemberInput(in, "cache-a", "cache-b")
			f.sigs["/dev/sdd"] = true
			f.sigs["/dev/sde"] = true
		}
		f.expect = url.Values{"cmdWipefs": {slot}}
		f.update = func() { clear(f.sigs) }
	case "storage.disk.format":
		in["target"] = "disk-a"
		setMemberInput(in, "disk-a", "cache-a", "cache-b", "parity-id")
		f.state["fsState"] = "Started"
		f.state["mdState"] = "STARTED"
		f.state["fsNumUnmountable"] = "2"
		f.state["fsUnmountableMask"] = "80000002"
		f.rows["disk1"]["fsStatus"] = "Unmountable: no filesystem"
		f.rows["cache"]["fsStatus"] = "Unmountable: no filesystem"
		f.expect = url.Values{"cmdFormat": {"Format"}, "unmountable_mask": {"80000002"}, "startState": {"STARTED"}}
		f.update = func() {
			f.rows["disk1"]["fsStatus"] = "Mounted"
			f.rows["cache"]["fsStatus"] = "Mounted"
			f.state["fsNumUnmountable"] = "0"
		}
	case "storage.disk.clear", "storage.disk.rebuild.start", "storage.disk.rebuild.cancel":
		in["target"] = "disk-a"
		setMemberInput(in, array...)
		f.state["fsState"] = "Started"
		f.state["mdState"] = "STARTED"
		verb := "cmdCheckSync"
		label := "Sync"
		f.state["mdResyncAction"] = "recon D1"
		f.rows["disk1"]["status"] = "DISK_INVALID"
		switch action {
		case "storage.disk.clear":
			verb = "cmdCheckClear"
			label = "Clear"
			f.rows["disk1"]["status"] = "DISK_NEW"
			f.state["mdResyncAction"] = "clear"
		case "storage.disk.rebuild.cancel":
			verb = "cmdCheckCancel"
			label = ""
			f.state["mdResync"] = "1"
			f.state["mdResyncPos"] = "200"
		}
		f.expect = url.Values{verb: {label}, "startState": {"STARTED"}}
		f.update = func() {
			if action == "storage.disk.rebuild.cancel" {
				f.state["mdResync"] = "0"
				f.state["mdResyncPos"] = "0"
			} else {
				f.state["mdResync"] = "1"
				f.state["mdResyncPos"] = "200"
			}
		}
	}
	f.save()
	return in
}
func TestStorageTopologyNativeForms(t *testing.T) {
	for _, action := range fixtureTopologyOperations() {
		t.Run(action, func(t *testing.T) {
			f := newStorageLayout(t)
			in := f.prepare(action)
			keys, _, e := topologyRequest(action, in)
			if e != nil {
				t.Fatal(e)
			}
			gen, e := f.n.TopologyVersion(t.Context(), action, in)
			if e != nil {
				t.Fatal("native conditions", e)
			}
			if _, e = f.n.ChangeTopology(WithGrant(t.Context(), action, []string{"disk:wrong"}), action, in, gen); e == nil || f.writes != 0 {
				t.Fatal("authorization")
			}
			ctx := WithGrant(t.Context(), action, keys)
			if _, e = f.n.ChangeTopology(ctx, action, in, "old-generation"); !errors.Is(e, ErrNotApplied) || f.writes != 0 {
				t.Fatal("stale native generation")
			}
			r, e := f.n.ChangeTopology(ctx, action, in, gen)
			if e != nil || f.writes != 1 || r.Ref == "" || r.Values["members"] != strings.Join(mustMembers(t, action, in), ",") {
				t.Fatal("unverified mutation", r, e)
			}
		})
	}
}
func mustMembers(t *testing.T, action string, in map[string]any) []string {
	t.Helper()
	_, m, e := topologyRequest(action, in)
	if e != nil {
		t.Fatal(e)
	}
	return m
}
func TestStorageTopologyGlobalFormatAndBoot(t *testing.T) {
	f := newStorageLayout(t)
	action := "storage.disk.format"
	in := f.prepare(action)
	for _, wrong := range [][]string{{"disk-a"}, {"disk-a", "cache-a", "parity-id"}, {"disk-a", "cache-a", "cache-b"}, {"disk-a", "disk-b", "cache-a", "cache-b", "parity-id"}} {
		setMemberInput(in, wrong...)
		if _, e := f.n.TopologyVersion(t.Context(), action, in); e == nil {
			t.Fatal("global format claims did not match affected set", wrong)
		}
	}
	setMemberInput(in, "disk-a", "cache-a", "cache-b", "parity-id")
	f.rows["cache"]["bootPool"] = "dedicated"
	f.save()
	if _, e := f.n.TopologyVersion(t.Context(), action, in); e == nil || f.writes != 0 {
		t.Fatal("boot pool included")
	}
}
func TestStorageTopologyRefusesFalseReadback(t *testing.T) {
	for _, action := range fixtureTopologyOperations() {
		t.Run(action, func(t *testing.T) {
			f := newStorageLayout(t)
			in := f.prepare(action)
			p, e := f.n.prepareTopology(t.Context(), action, in)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = f.n.topologyReadback(t.Context(), p, p.before, in); e == nil {
				t.Fatal("unchanged native state accepted")
			}
			f.update()
			f.rows["flash"]["device"] = "changed"
			f.save()
			now, e := f.n.topologyState()
			if e != nil {
				t.Fatal(e)
			}
			if _, e = f.n.topologyReadback(t.Context(), p, now, in); e == nil {
				t.Fatal("unexpected boot-device change accepted")
			}
		})
	}
}
func TestStorageSignaturesRejectUnverifiedDevices(t *testing.T) {
	for _, node := range []blockObservation{{Name: "/dev/sdb", Type: "disk", DevNo: "8:16"}, {Name: "/dev/sdb", Type: "disk", DevNo: "8:16", Mounts: []*string{new("/boot")}}, {Name: "/dev/sdb", Type: "disk", DevNo: "8:16", Mounts: []*string{nil}, Children: []blockObservation{{Name: "/dev/dm-1", Type: "crypt", DevNo: "253:1", Mounts: []*string{nil}}}}} {
		n := NativeStorage{tool: func(ctx context.Context, path string, a ...string) (string, error) {
			if path == "/bin/lsblk" {
				r, _ := json.Marshal(map[string]any{"blockdevices": []blockObservation{node}})
				return string(r), nil
			}
			return `{"signatures":[]}`, nil
		}}
		if _, _, e := n.deviceSignatures(t.Context(), "sdb"); e == nil {
			t.Fatal("unverified or still-mounted block tree")
		}
	}
}

func TestStorageTopologyKernelNameReuse(t *testing.T) {
	f := newStorageLayout(t)
	action := "storage.disk.wipe"
	in := f.prepare(action)
	gen, e := f.n.TopologyVersion(t.Context(), action, in)
	if e != nil {
		t.Fatal(e)
	}
	f.write("/run/udev/data/b8:16", "E:ID_SERIAL=other-drive\n")
	keys, _, _ := topologyRequest(action, in)
	if _, e = f.n.ChangeTopology(WithGrant(t.Context(), action, keys), action, in, gen); !errors.Is(e, ErrNotApplied) || f.writes != 0 {
		t.Fatal("replacement device received wipe")
	}
}

func TestArrayTopologyWithMountedDedicatedBoot(t *testing.T) {
	for _, action := range []string{"storage.array.maintenance_mode.start", "storage.array.new_config"} {
		t.Run(action, func(t *testing.T) {
			f := newStorageLayout(t)
			in := f.prepare(action)
			f.slot("boot", "Cache", 33, "flash-protected", "sdx")
			f.rows["flash"]["idx"] = "34"
			f.rows["boot"]["bootPool"] = "dedicated"
			f.rows["boot"]["fsStatus"] = "Mounted"
			f.save()
			f.write("/proc/self/mountinfo", "1 0 0:1 / / rw - rootfs rootfs rw\n2 1 0:2 / /boot rw - zfs flash/boot rw\n")
			plan, err := f.n.prepareTopology(t.Context(), action, in)
			if err != nil {
				t.Fatal("protected boot incorrectly counted as an array member", err)
			}
			if action == "storage.array.new_config" {
				in["preserve_pools"] = false
				if _, err := f.n.TopologyVersion(t.Context(), action, in); err == nil {
					t.Fatal("permitted clearing a dedicated boot pool")
				}
				in["preserve_pools"] = true
			}
			f.update()
			f.save()
			now, err := f.n.topologyState()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.n.topologyReadback(t.Context(), plan, now, in); err != nil {
				t.Fatal("unchanged mounted internal boot prevented readback", err)
			}
			boot := now.slots["boot"]
			boot.FSStatus = "Unmounted"
			now.slots["boot"] = boot
			if _, err := f.n.topologyReadback(t.Context(), plan, now, in); err == nil {
				t.Fatal("accepted an unmounted dedicated boot filesystem")
			}
			boot.FSStatus = "Mounted"
			boot.Device = "sdz"
			now.slots["boot"] = boot
			if _, err := f.n.topologyReadback(t.Context(), plan, now, in); err == nil {
				t.Fatal("accepted a changed boot assignment")
			}
		})
	}
}

func TestStorageTopologyDedicatedInternalBootAliases(t *testing.T) {
	f := newStorageLayout(t)
	f.rows["flash"]["idx"] = "34"
	f.slot("boot", "Cache", 33, "flash-protected", "sdx")
	f.rows["boot"]["bootPool"] = "dedicated"
	f.save()
	state, e := f.n.topologyState()
	if e != nil || !state.slots["boot"].protected() || !state.slots["flash"].protected() || state.byID["flash-protected"].Name != "flash" {
		t.Fatal("missing protected assignments", e)
	}
	for _, op := range []string{"storage.disk.wipe", "storage.pool.erase", "storage.pool.remove"} {
		in := map[string]any{"target": "boot", "confirm": true, "members": []any{"flash-protected"}}
		if op == "storage.disk.wipe" {
			in["target"] = "flash-protected"
		}
		if _, e := f.n.TopologyVersion(t.Context(), op, in); e == nil {
			t.Fatal("allowed protected slot", op)
		}
	}
	positive := f.prepare("storage.pool.create")
	if _, e := f.n.TopologyVersion(t.Context(), "storage.pool.create", positive); e != nil {
		t.Fatal("unrelated pool blocked", e)
	}
	f.slot("cache3", "Cache", 35, "flash-protected", "sdx")
	f.save()
	if _, e := f.n.topologyState(); e == nil {
		t.Fatal("third duplicate accepted")
	}
	delete(f.rows, "cache3")
	f.rows["boot"]["bootPool"] = "no"
	f.save()
	if _, e := f.n.topologyState(); e == nil {
		t.Fatal("ambiguous boot alias accepted")
	}
}

func TestStorageTopologyPoolSlotIndexShift(t *testing.T) {
	f := newStorageLayout(t)
	f.slot("flash", "Boot", 33, "boot-device", "nvme0n1")
	f.slot("boot", "Cache", 30, "boot-device", "nvme0n1")
	f.rows["boot"]["bootPool"] = "dedicated"
	f.save()
	before, err := f.n.topologyState()
	if err != nil {
		t.Fatal(err)
	}
	for name, idx := range map[string]string{"cache": "33", "cache2": "34", "flash": "35"} {
		f.rows[name]["idx"] = idx
	}
	f.slot("fast", "Cache", 31, "", "")
	f.slot("fast2", "Cache", 32, "", "")
	f.save()
	after, err := f.n.topologyState()
	if err != nil || !preservedPoolLayout(after, before, "fast") {
		t.Fatal("valid insertion/removal refused", err)
	}
	for _, tc := range []struct{ name, field, value string }{
		{"disk1", "idx", "10"}, {"flash", "idx", "36"}, {"flash", "idSb", "replacement"}, {"cache", "id", "changed"}, {"cache", "device", "newdev"},
		{"cache", "bootPool", "dedicated"}, {"fast", "device", "sdy"}, {"fast2", "idx", "40"},
	} {
		old := f.rows[tc.name][tc.field]
		f.rows[tc.name][tc.field] = tc.value
		f.save()
		changed, err := f.n.topologyState()
		if err == nil && preservedPoolLayout(changed, before, "fast") {
			t.Fatalf("accepted change to %s.%s", tc.name, tc.field)
		}
		f.rows[tc.name][tc.field] = old
	}
}

// A never-configured array only lists the slots emhttpd knows about, so
// assigning the first disk to an unlisted canonical slot must still work.
func TestStorageTopologyAssignEmptySlot(t *testing.T) {
	f := newStorageLayout(t)
	delete(f.rows, "disk3")
	f.save()
	in := map[string]any{"slot": "disk3", "target": "available", "members": []any{"available"}, "confirm": true}
	keys, _, e := topologyRequest("storage.disk.slot.assign", in)
	if e != nil {
		t.Fatal(e)
	}
	gen, e := f.n.TopologyVersion(t.Context(), "storage.disk.slot.assign", in)
	if e != nil {
		t.Fatal("unlisted slot rejected:", e)
	}
	f.expect = url.Values{"changeDevice": {"apply"}, "slotId.3": {"available"}}
	f.update = func() { f.slot("disk3", "Data", 3, "available", "sdf") }
	ctx := WithGrant(t.Context(), "storage.disk.slot.assign", keys)
	r, e := f.n.ChangeTopology(ctx, "storage.disk.slot.assign", in, gen)
	if e != nil || f.writes != 1 || r.Values["assigned_id"] != "available" {
		t.Fatal("assign into unlisted slot", r, e, f.writes)
	}
}
