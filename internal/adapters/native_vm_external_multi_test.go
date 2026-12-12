package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

type checkpointFixture struct {
	t                            *testing.T
	n                            NativeVMs
	dir, xml, meta, img, sibling string
	parents                      map[string]string
	base                         map[string]string
	creates, defines             int
}

func checkpointDisk(drive, path, kind string) string {
	return "<disk type='file' device='disk'><driver name='qemu' type='" + kind + "' cache='none'/><source file='" + path + "'/><target dev='" + drive + "' bus='virtio'/></disk>"
}
func newCheckpointFixture(t *testing.T, img string) *checkpointFixture {
	n := vmFixture(t)
	f := &checkpointFixture{t: t, n: n, img: img, dir: "/mnt/user/domains/" + testDomain, parents: map[string]string{}, base: map[string]string{}}
	vmWriteFile(t, n, "/boot/config/domain.cfg", "DOMAINDIR=\"/mnt/user/domains/\"\n")
	if e := os.MkdirAll(n.vmPath("/etc/libvirt/qemu"), 0700); e != nil {
		t.Fatal(e)
	}
	var nodes string
	for j, d := range []string{"vda", "vdb"} {
		base := filepath.Join(f.dir, d+".raw")
		vmWriteFile(t, n, base, strings.Repeat(string(rune('a'+j)), 65536))
		f.base[d] = base
		f.parents[base] = ""
		nodes += checkpointDisk(d, base, "raw")
	}
	f.xml = strings.Replace(vmModelXML(testDomain, "test"), "</devices>", nodes+"</devices>", 1)
	f.n.tool = f.tool
	return f
}
func (f *checkpointFixture) qemu(args ...string) (string, error) {
	c := exec.CommandContext(f.t.Context(), f.img, args...)
	c.Dir = f.n.vmPath(f.dir)
	out, e := c.CombinedOutput()
	if e != nil {
		return "", fmt.Errorf("qemu-img %s: %s: %w", args[0], out, e)
	}
	return strings.TrimSpace(string(out)), nil
}
func (f *checkpointFixture) image(ctx context.Context, path, kind string) (string, error) {
	if f.img != "" {
		out, e := f.qemu("info", "-U", "--output=json", "-f", kind, f.n.vmPath(path))
		if e != nil {
			return "", e
		}
		var info map[string]any
		if e = json.Unmarshal([]byte(out), &info); e != nil {
			return "", e
		}
		if b, ok := info["full-backing-filename"].(string); ok {
			p, e := filepath.Rel(f.n.root, b)
			if e != nil || strings.HasPrefix(p, "..") {
				return "", errTarget
			}
			info["full-backing-filename"] = "/" + p
		}
		data, e := json.Marshal(info)
		return string(data), e
	}
	parent, ok := f.parents[path]
	if !ok {
		return "", errTarget
	}
	parentKind := ""
	if parent != "" {
		parentKind = "qcow2"
		if filepath.Ext(parent) == ".raw" {
			parentKind = "raw"
		}
	}
	b, e := json.Marshal(map[string]any{"format": kind, "virtual-size": 65536, "full-backing-filename": parent, "backing-filename-format": parentKind})
	return string(b), e
}
func (f *checkpointFixture) tool(ctx context.Context, prog string, a ...string) (string, error) {
	switch a[0] {
	case "list":
		if f.sibling != "" {
			return testDomain + "\n" + otherDomain, nil
		}
		return testDomain, nil
	case "dumpxml":
		if a[1] == otherDomain {
			return f.sibling, nil
		}
		return f.xml, nil
	case "domstate":
		return "shut off", nil
	case "dominfo":
		return "UUID: " + testDomain + "\nManaged save: no", nil
	case "snapshot-list":
		if a[1] == testDomain {
			return f.meta, nil
		}
		return "", nil
	case "info":
		if prog != qemuImg {
			return "", errTarget
		}
		return f.image(ctx, strings.TrimPrefix(a[len(a)-1], f.n.root), a[2])
	case "snapshot-create-as":
		if !slices.Equal(a[:6], []string{"snapshot-create-as", testDomain, "--name", a[3], "--atomic", "--disk-only"}) {
			return "", errTarget
		}
		f.creates++
		f.meta = a[3]
		disks, e := vmDisks(f.xml)
		if e != nil {
			return "", e
		}
		for pos := 6; pos < len(a); pos += 2 {
			if a[pos] != "--diskspec" {
				return "", errTarget
			}
			spec := strings.Split(a[pos+1], ",")
			if slices.Equal(spec, []string{"sda", "snapshot=no"}) {
				continue
			}
			if len(spec) != 3 || spec[1] != "snapshot=external" {
				return "", errTarget
			}
			drive := spec[0]
			dest := strings.TrimPrefix(spec[2], "file=")
			base := disks[drive].Source.File
			kind := disks[drive].Driver.Type
			if f.img != "" {
				if _, e = f.qemu("create", "-q", "-f", "qcow2", "-F", kind, "-b", filepath.Base(base), f.n.vmPath(dest)); e != nil {
					return "", e
				}
			} else {
				vmWriteFile(f.t, f.n, dest, "overlay")
			}
			f.parents[dest] = base
			nodes, e := powerXML([]byte(f.xml), "domain/devices/disk")
			if e != nil {
				return "", e
			}
			for _, node := range nodes["domain/devices/disk"] {
				var d vmDiskDescription
				if xml.Unmarshal([]byte(f.xml[node.start:node.end]), &d) != nil {
					return "", errTarget
				}
				if d.Target.Dev == drive {
					f.xml = f.xml[:node.start] + checkpointDisk(drive, dest, "qcow2") + f.xml[node.end:]
					break
				}
			}
		}
		return "", nil
	case "snapshot-dumpxml":
		if a[2] != f.meta {
			return "", errTarget
		}
		return "<domainsnapshot><name>" + f.meta + "</name><creationTime>12</creationTime><domain><uuid>" + testDomain + "</uuid></domain><state>shutoff</state></domainsnapshot>", nil
	case "snapshot-delete":
		if a[2] != f.meta || a[3] != "--metadata" {
			return "", errTarget
		}
		f.meta = ""
		return "", nil
	case "define":
		b, e := os.ReadFile(a[1])
		if e != nil {
			return "", e
		}
		f.xml = string(b)
		f.defines++
		return "", nil
	}
	return "", errTarget
}
func (f *checkpointFixture) call(verb, name string, extras map[string]any) (Reference, error) {
	in := map[string]any{"target": testDomain, "name": name, "drives": []any{"vdb", "vda"}, "confirm": true}
	for k, v := range extras {
		in[k] = v
	}
	a := "vm.external_snapshot." + verb
	_, keys, e := vmRequest(a, in)
	if e != nil {
		return Reference{}, e
	}
	return f.n.Manage(WithGrant(f.t.Context(), a, keys), a, in)
}

// Simulate guest writes offline by publishing a QCOW2 delta with the requested
// visible bytes against its actual parent. qemu-img reads the resulting chain.
func (f *checkpointFixture) data(drive string, write byte) byte {
	f.t.Helper()
	d, e := vmDisks(f.xml)
	if e != nil {
		f.t.Fatal(e)
	}
	current := d[drive].Source.File
	temporary := filepath.Join(f.t.TempDir(), "view.raw")
	if write != 0 {
		content := bytes.Repeat([]byte{write}, 65536)
		if e = os.WriteFile(temporary, content, 0600); e != nil {
			f.t.Fatal(e)
		}
		info, e := f.image(f.t.Context(), current, d[drive].Driver.Type)
		if e != nil {
			f.t.Fatal(e)
		}
		var disk struct {
			Parent string `json:"full-backing-filename"`
			Kind   string `json:"backing-filename-format"`
		}
		if e = json.Unmarshal([]byte(info), &disk); e != nil || disk.Parent == "" || disk.Kind == "" {
			f.t.Fatal("missing backing image", e)
		}
		parent, kind := disk.Parent, disk.Kind
		// Keep the new image adjacent to its relative parent.
		next := f.n.vmPath(current) + ".tmp"
		if _, e = f.qemu("convert", "-q", "-f", "raw", "-O", "qcow2", "-F", kind, "-B", filepath.Base(parent), temporary, next); e != nil {
			f.t.Fatal(e)
		}
		if e = os.Rename(next, f.n.vmPath(current)); e != nil {
			f.t.Fatal(e)
		}
		if e = os.Remove(temporary); e != nil {
			f.t.Fatal(e)
		}
	}
	if _, e = f.qemu("convert", "-q", "-f", d[drive].Driver.Type, "-O", "raw", f.n.vmPath(current), temporary); e != nil {
		f.t.Fatal(e)
	}
	buf, e := os.ReadFile(temporary)
	if e != nil || len(buf) != 65536 || !bytes.Equal(buf, bytes.Repeat(buf[:1], len(buf))) {
		f.t.Fatal("incorrect guest disk data", e)
	}
	return buf[0]
}
func TestVMExternalMultiDiskChain(t *testing.T) {
	t.Run("transport", func(t *testing.T) { exerciseCheckpointChain(t, "") })
	t.Run("qemu-img", func(t *testing.T) {
		img, e := exec.LookPath("qemu-img")
		if e != nil {
			t.Skip("qemu-img unavailable")
		}
		exerciseCheckpointChain(t, img)
	})
}
func exerciseCheckpointChain(t *testing.T, img string) {
	f := newCheckpointFixture(t, img)
	expect := func(op, name string, extras map[string]any) Reference {
		t.Helper()
		r, e := f.call(op, name, extras)
		if e != nil {
			t.Fatal(op, name, e)
		}
		return r
	}
	refuse := func(op, name string, extras map[string]any) {
		t.Helper()
		if _, e := f.call(op, name, extras); e == nil {
			t.Fatal("unverified operation", op, name)
		}
	}
	refuse("create", "First", map[string]any{"drives": []any{"vda"}})
	refuse("create", "First", map[string]any{"drive": "vda"})
	refuse("create", "First", map[string]any{"drives": []any{"vda", "vda"}})
	if f.creates != 0 {
		t.Fatal("invalid selection dispatched")
	}
	expect("create", "First", nil)
	if img != "" {
		if f.data("vda", 'A') != 'A' || f.data("vdb", 'B') != 'B' {
			t.Fatal("first written data")
		}
	}
	expect("create", "Second", nil)
	if img != "" {
		if f.data("vda", 'X') != 'X' || f.data("vdb", 'Y') != 'Y' {
			t.Fatal("second written data")
		}
	}
	_, rows, _, e := f.n.externalDB("test")
	if e != nil {
		t.Fatal(e)
	}
	var second externalRecord
	if json.Unmarshal(rows["Second"], &second) != nil || second.Parent != "First" || len(second.Disks) != 2 || len(second.Backing["vda"]) != 3 || len(second.Backing["rvdb"]) != 3 {
		t.Fatal("missing parent or disk")
	}
	refuse("remove", "First", map[string]any{"delete_images": true})
	refuse("revert", "First", nil)
	refuse("revert", "First", map[string]any{"newer": []any{"Wrong"}})
	in := map[string]any{"target": testDomain, "name": "First", "drives": []any{"vdb", "vda"}, "confirm": true, "newer": []any{"Second"}}
	a := "vm.external_snapshot.revert"
	_, keys, e := vmRequest(a, in)
	if e != nil || !slices.Contains(keys, catalog.SnapshotKey(testDomain, "Second")) {
		t.Fatal(keys, e)
	}
	for i := range keys {
		partial := slices.Delete(slices.Clone(keys), i, i+1)
		if _, e := f.n.Manage(WithGrant(t.Context(), a, partial), a, in); e == nil || f.defines != 0 {
			t.Fatal("missing grant reached libvirt")
		}
	}
	r := expect("revert", "First", map[string]any{"newer": []any{"Second"}})
	if r.Values["vda.active_image"] != "vda.raw" || r.Values["vdb.active_depth"] != "0" || f.defines != 1 {
		t.Fatal("multi-disk pivot", r)
	}
	if img != "" {
		if f.data("vda", 0) != 'a' || f.data("vdb", 0) != 'b' {
			t.Fatal("snapshot rollback altered base data")
		}
	}
	rm := map[string]any{"delete_images": true}
	refuse("remove", "First", rm) // Second still references First.
	candidate := filepath.Join(f.dir, "vda.Secondqcow2")
	f.sibling = strings.Replace(vmModelXML(otherDomain, "sibling"), "</devices>", checkpointDisk("vda", candidate, "qcow2")+"</devices>", 1)
	refuse("remove", "Second", rm)
	f.sibling = ""
	r = expect("remove", "Second", rm)
	if r.Values["deleted_images"] != "2" || r.Values["overlay_retained"] != "no" {
		t.Fatal(r)
	}
	for _, drive := range []string{"vda", "vdb"} {
		if _, e = os.Stat(f.n.vmPath(filepath.Join(f.dir, drive+".Secondqcow2"))); !errors.Is(e, os.ErrNotExist) {
			t.Fatal("overlay still present")
		}
		if _, e = os.Stat(f.n.vmPath(filepath.Join(f.dir, drive+".Firstqcow2"))); e != nil {
			t.Fatal("parent removed")
		}
	}
	expect("remove", "First", rm)
	rowsView, e := f.n.ExternalSnapshots(t.Context(), testDomain)
	if e != nil || rowsView.Values["count"] != "0" {
		t.Fatal(rowsView, e)
	}
	if !strings.Contains(f.xml, "cache=\"none\"") && !strings.Contains(f.xml, "cache='none'") {
		t.Fatal("native disk tuning lost")
	}
}

func TestVMExternalExistingIDEDisks(t *testing.T) {
	f := newCheckpointFixture(t, "")
	f.xml = strings.Replace(f.xml, "dev='vda' bus='virtio'", "dev='hdc' bus='ide'", 1)
	f.xml = strings.Replace(f.xml, "dev='vdb' bus='virtio'", "dev='sdb' bus='sata'", 1)
	in := map[string]any{"target": testDomain, "name": "Existing", "confirm": true, "drives": []any{"hdc", "sdb"}}
	const action = "vm.external_snapshot.create"
	_, keys, err := vmRequest(action, in)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"vm:" + testDomain, catalog.SnapshotKey(testDomain, "Existing"), "vm-disk:" + testDomain + "/hdc", "vm-disk:" + testDomain + "/sdb"}
	if !slices.Equal(keys, want) {
		t.Fatal(keys)
	}
	if _, err = f.n.Manage(WithGrant(t.Context(), action, keys[:3]), action, in); err == nil || f.creates != 0 {
		t.Fatal("missing SATA resource accepted")
	}
	if _, err = f.n.Manage(WithGrant(t.Context(), action, keys), action, in); err != nil {
		t.Fatal(err)
	}
	// The fixture's sda is a CD-ROM. A matching target spelling does not
	// turn it into an authorized writable disk.
	in["name"], in["drives"] = "Optical", []any{"hdc", "sda", "sdb"}
	_, keys, err = vmRequest(action, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.n.Manage(WithGrant(t.Context(), action, keys), action, in); err == nil || f.creates != 1 {
		t.Fatal("optical device included in snapshot")
	}
}
