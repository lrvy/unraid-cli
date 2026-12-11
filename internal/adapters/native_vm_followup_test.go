package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func TestVMManagedSaveRestoreAndWake(t *testing.T) {
	state, image := "running", "no"
	managedUUID := testDomain
	n := NativeVMs{tool: func(ctx context.Context, path string, args ...string) (string, error) {
		if len(args) < 2 || args[1] != testDomain {
			return "", errTarget
		}
		switch args[0] {
		case "domstate":
			return state, nil
		case "dominfo":
			return "UUID: " + testDomain + "\nManaged save: " + image, nil
		case "managedsave-dumpxml":
			return "<domain><uuid>" + managedUUID + "</uuid></domain>", nil
		case "dumpxml":
			return vmModelXML(testDomain, "test"), nil
		case "managedsave":
			state, image = "shut off", "yes"
		case "start":
			state, image = "running", "no"
		case "dompmwakeup":
			state = "running"
		default:
			return "", errTarget
		}
		return "", nil
	}}
	in := map[string]any{"target": testDomain}
	key := "vm:" + testDomain
	call := func(action string) (Reference, error) {
		return n.Manage(WithGrant(t.Context(), action, []string{key}), action, in)
	}
	r, e := call("vm.lifecycle.managed_save")
	if e != nil || r.Values["managed_save"] != "yes" || len(r.Values["image_digest"]) != 64 {
		t.Fatal(r, e)
	}
	managedUUID = otherDomain
	if _, e = call("vm.lifecycle.managed_restore"); !errors.Is(e, ErrNotApplied) || state != "shut off" {
		t.Fatal("restored sibling save")
	}
	managedUUID = testDomain
	r, e = call("vm.lifecycle.managed_restore")
	if e != nil || r.Values["managed_save"] != "no" || state != "running" {
		t.Fatal(r, e)
	}
	if _, e = call("vm.lifecycle.wakeup"); !errors.Is(e, ErrNotApplied) {
		t.Fatal("woke unsuspended guest")
	}
	state = "pmsuspended"
	r, e = call("vm.lifecycle.wakeup")
	if e != nil || r.Values["state"] != "running" {
		t.Fatal(r, e)
	}
}
func TestVMVirtIODriverSelection(t *testing.T) {
	n := vmFixture(t)
	name := "virtio-win-0.1.208-1.iso"
	path := "/mnt/user/isos/" + name
	vmWriteFile(t, n, "/boot/config/domain.cfg", "MEDIADIR=\"/mnt/user/isos/\"\nEXTRA=\"keep\"\n")
	iso := make([]byte, 18*2048)
	copy(iso[16*2048:], []byte{0, 'C', 'D', '0', '0', '1', 1})
	copy(iso[17*2048:], []byte{1, 'C', 'D', '0', '0', '1', 1})
	vmWriteFile(t, n, path, string(iso))
	a := "vm.virtio.select"
	keys := []string{"vm-media:" + name, "host"}
	in := map[string]any{"target": name, "sha256": disk.Hash(iso)}
	if _, e := n.Manage(WithGrant(t.Context(), a, keys[:1]), a, in); e == nil {
		t.Fatal("missing host grant")
	}
	d, e := n.VirtIOInfo(t.Context(), name)
	if e != nil || d.Values["selected"] != "no" || d.Values["sha256"] != in["sha256"] {
		t.Fatal(d, e)
	}
	gen, e := n.ManageVersion(t.Context(), a, keys[0], in)
	if e != nil {
		t.Fatal(e)
	}
	r, e := n.Manage(WithGrant(t.Context(), a, keys), a, in, gen)
	if e != nil || r.Values["selected"] != "yes" {
		t.Fatal(r, e)
	}
	if _, e = n.Manage(WithGrant(t.Context(), a, keys), a, in, gen); !errors.Is(e, ErrNotApplied) {
		t.Fatal("stale settings generation")
	}
	vmWriteFile(t, n, path, "wrong format")
	if _, e = n.VirtIOInfo(t.Context(), name); e == nil {
		t.Fatal("accepted truncated media")
	}
}
func TestVMExternalSnapshotOfflineLifecycle(t *testing.T) {
	n := vmFixture(t)
	const drive = "vda"
	const name = "First"
	dir := "/mnt/user/domains/" + testDomain
	base := dir + "/vda.raw"
	overlay := dir + "/vda.Firstqcow2"
	vmWriteFile(t, n, "/boot/config/domain.cfg", "DOMAINDIR=\"/mnt/user/domains/\"\n")
	vmWriteFile(t, n, base, "initial bytes")
	if e := os.MkdirAll(n.vmPath("/etc/libvirt/qemu"), 0700); e != nil {
		t.Fatal(e)
	}
	node := func(file, kind string) string {
		return "<disk type='file' device='disk'><driver name='qemu' type='" + kind + "'/><source file='" + file + "'/><target dev='vda'/></disk>"
	}
	xml := vmModelXML(testDomain, "test")
	i, j := strings.Index(xml, "<disk "), strings.Index(xml, "</disk>")+len("</disk>")
	xml = xml[:i] + node(base, "raw") + xml[j:]
	metadata := false
	creates := 0
	falseNative := false
	n.tool = func(ctx context.Context, p string, a ...string) (string, error) {
		switch a[0] {
		case "dumpxml":
			return xml, nil
		case "domstate":
			return "shut off", nil
		case "dominfo":
			return "UUID: " + testDomain + "\nManaged save: no", nil
		case "snapshot-list":
			if metadata {
				return name, nil
			}
			return "", nil
		case "snapshot-dumpxml":
			if !metadata {
				return "", errTarget
			}
			return "<domainsnapshot><name>First</name><creationTime>12</creationTime><domain><uuid>" + testDomain + "</uuid></domain><state>shutoff</state></domainsnapshot>", nil
		case "info":
			if p != qemuImg {
				return "", errTarget
			}
			if filepath.Base(a[len(a)-1]) == "vda.raw" {
				return `{"format":"raw","virtual-size":64}`, nil
			}
			return fmt.Sprintf(`{"format":"qcow2","virtual-size":64,"full-backing-filename":%q}`, base), nil
		case "snapshot-create-as":
			creates++
			if falseNative {
				return "", nil
			}
			if a[len(a)-1] != "vda,snapshot=external,file="+overlay {
				return "", errTarget
			}
			metadata = true
			xml = strings.Replace(xml, node(base, "raw"), node(overlay, "qcow2"), 1)
			vmWriteFile(t, n, overlay, "private guest writes")
			return "", nil
		case "snapshot-delete":
			if a[len(a)-1] != "--metadata" {
				return "", errTarget
			}
			metadata = false
			return "", nil
		case "define":
			b, e := os.ReadFile(a[1])
			xml = string(b)
			return "", e
		}
		return "", errTarget
	}
	in := map[string]any{"target": testDomain, "name": name, "drive": drive, "confirm": true}
	keys := []string{"vm:" + testDomain, "snapshot:" + testDomain + "/" + name, "vm-disk:" + testDomain + "/vda"}
	call := func(op string) (Reference, error) {
		a := "vm.external_snapshot." + op
		return n.Manage(WithGrant(t.Context(), a, keys), a, in)
	}
	a := "vm.external_snapshot.create"
	if _, e := n.Manage(WithGrant(t.Context(), a, keys[:2]), a, in); e == nil || creates != 0 {
		t.Fatal("needed all grants")
	}
	falseNative = true
	if _, e := call("create"); e == nil {
		t.Fatal("no native effect")
	}
	falseNative = false
	r, e := call("create")
	if e != nil || r.Values["active_image"] != "vda.Firstqcow2" || metadata {
		t.Fatal(r, e)
	}
	db, e := n.ExternalSnapshots(t.Context(), testDomain)
	if e != nil || db.Values["First.method"] != "QEMU" {
		t.Fatal(db, e)
	}
	if _, e = call("remove"); !errors.Is(e, ErrNotApplied) {
		t.Fatal("removed active snapshot")
	}
	r, e = call("revert")
	if e != nil || r.Values["active_image"] != "vda.raw" {
		t.Fatal(r, e)
	}
	r, e = call("remove")
	if e != nil || r.Values["registered"] != "false" {
		t.Fatal(r, e)
	}
	if b, e := os.ReadFile(n.vmPath(base)); e != nil || string(b) != "initial bytes" {
		t.Fatal("base bytes changed")
	}
	if b, e := os.ReadFile(n.vmPath(overlay)); e != nil || string(b) != "private guest writes" {
		t.Fatal("detached overlay lost")
	}
}
