package catalog

import (
	"errors"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

var externalVMDrive = pattern("^(vd|sd|hd)[a-z]{1,2}$")
var externalVMName = pattern("^[A-Za-z][A-Za-z0-9_-]{0,63}$")

func ExternalVMSnapshot(action string) bool {
	return action == "vm.external_snapshot.create" || action == "vm.external_snapshot.revert" || action == "vm.external_snapshot.remove"
}

// An external snapshot token needs all three resource classes on the same VM.
func HasExternalSnapshotScopes(targets []string) bool {
	if targets == nil {
		return true
	}
	type grants struct{ vm, disk, snapshot bool }
	perVM := map[string]grants{}
	for _, key := range targets {
		kind, value, ok := strings.Cut(key, ":")
		if !ok {
			continue
		}
		id, member, compound := strings.Cut(value, "/")
		if !uuid.Valid(id) {
			continue
		}
		g := perVM[id]
		switch kind {
		case "vm":
			g.vm = g.vm || !compound
		case "vm-disk":
			g.disk = g.disk || compound && externalVMDrive.Valid(member)
		case "snapshot":
			g.snapshot = g.snapshot || compound && externalVMName.Valid(member)
		}
		if g.vm && g.disk && g.snapshot {
			return true
		}
		perVM[id] = g
	}
	return false
}

var webUIHost = pattern(`^([A-Za-z0-9][A-Za-z0-9.-]{0,252}|\[[A-Fa-f0-9:.]{2,45}\])(:[0-9]{1,5})?$`)

// ValidWebUIHost accepts a WebGUI HTTP Host value used in console handoffs.
func ValidWebUIHost(host string) bool {
	if !webUIHost.Valid(host) {
		return false
	}
	u, err := url.Parse("//" + host)
	if err != nil {
		return false
	}
	if strings.HasPrefix(host, "[") {
		ip, err := netip.ParseAddr(u.Hostname())
		if err != nil || !ip.Is6() {
			return false
		}
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		return err == nil && n > 0
	}
	return true
}

// SnapshotKey identifies a named snapshot on one libvirt domain in grants and receipts.
func SnapshotKey(id, snapshot string) string { return "snapshot:" + id + "/" + snapshot }

func ParseSnapshotKey(key string) (id, snapshot string, ok bool) {
	value, ok := strings.CutPrefix(key, "snapshot:")
	if !ok {
		return "", "", false
	}
	id, snapshot, ok = strings.Cut(value, "/")
	return id, snapshot, ok && uuid.Valid(id) && name.Valid(snapshot)
}

// ExtraVMAction identifies operations whose preflight depends on both the input
// and the persistent definition (or verified absence of a new UUID).
func ExtraVMAction(id string) bool {
	switch id {
	case "vm.external_snapshot.create", "vm.external_snapshot.revert", "vm.external_snapshot.remove", "vm.virtio.remove", "vm.virtio.download", "vm.virtio.cancel", "vm.virtio.select", "vm.lifecycle.reset", "vm.lifecycle.managed_save", "vm.lifecycle.managed_restore", "vm.lifecycle.wakeup", "vm.disk.create", "vm.disk.resize", "vm.disk.detach", "vm.settings.update", "vm.template.save", "vm.template.import", "vm.template.delete", "vm.console.open", "vm.usb.hotplug", "vm.clone", "vm.create", "vm.update", "vm.delete", "vm.boot_order.update", "vm.lifecycle.restart", "vm.lifecycle.hibernate", "vm.cdrom.change":
		return true
	}
	return false
}

func vmManagementActions() []Action {
	type props = map[string]Schema
	memory := Schema{Type: "integer", Minimum: 1, Maximum: 1 << 30}
	cpus := Schema{Type: "integer", Minimum: 1, Maximum: 4096}
	boot := array(pattern("^(hd|cdrom|network|fd)$"), 4)
	out := Object(props{"values": {Type: "object"}}, "values")
	evidence := runSchema(Object(props{"ref": Str, "values": {Type: "object"}}, "ref", "values"))
	var actions []Action
	add := func(id string, p props, required []string, ev string) {
		if p == nil {
			p = props{}
		}
		p["target"] = uuid
		a := Action{ID: id, Target: "vm", Effect: "write", Input: Object(p, append(required, "target")...), Output: evidence, Preflight: true, Requires: []string{"virsh"}, Evidence: ev}
		if strings.HasSuffix(id, ".get") {
			a.Output = out
			a.Preflight = false
			a.Effect = "read"
		}
		actions = append(actions, a)
	}
	add("vm.config.get", nil, nil, "Persistent and active resource values and generations for the selected UUID")
	add("vm.logs.get", props{"tail": {Type: "integer", Minimum: 1, Maximum: 1000}}, nil, "Bounded tail of the selected domain's local QEMU log")
	add("vm.create", props{"name": name, "memory_mib": memory, "vcpus": cpus, "hypervisor": pattern("^(kvm|qemu)$"), "cdrom": Bool, "graphics": pattern("^(vnc|spice|none)$")}, []string{"name", "memory_mib", "vcpus"}, "New UUID, shut-off state, and verified persistent CPU and memory settings")
	add("vm.update", props{"memory_mib": memory, "vcpus": cpus}, []string{"memory_mib", "vcpus"}, "Stopped domain's memory and vCPU values updated together in the persistent XML")
	add("vm.delete", props{"confirm": Bool}, []string{"confirm"}, "Stopped definition removed without deleting disks, followed by a successful inventory excluding the UUID")
	add("vm.boot_order.update", props{"order": boot}, []string{"order"}, "Ordered boot device classes verified in the inactive XML")
	add("vm.lifecycle.restart", nil, nil, "Same domain's reboot event followed by running state")
	add("vm.lifecycle.reset", props{"confirm": Bool}, []string{"confirm"}, "Hard reset verified by a scoped reboot event and running state")
	add("vm.lifecycle.managed_save", nil, nil, "Managed save present for the same UUID after the VM shuts off")
	add("vm.lifecycle.managed_restore", nil, nil, "Previously verified managed image consumed and VM running")
	add("vm.lifecycle.wakeup", nil, nil, "Power-managed suspended guest wakes to running state")
	add("vm.lifecycle.hibernate", nil, nil, "Disk power-management suspend accepted; resulting power state read from libvirt")
	add("vm.cdrom.change", props{"drive": pattern("^(hd|sd|vd)[a-z]{1,2}$"), "iso": pattern("^[a-zA-Z0-9_][a-zA-Z0-9_. -]{0,110}\\.[iI][sS][oO]$")}, []string{"drive"}, "CD-ROM media verified for the selected drive in saved and active XML; omit iso to eject")

	templateName := pattern("^User-[A-Za-z0-9_][A-Za-z0-9_. -]{0,95}$")
	add("vm.template.save", props{"name": templateName}, []string{"name"}, "Native VM Manager resource template and source definition generation")
	add("vm.template.import", props{"template": Object(props{"os": pattern("^(linux|windows|freebsd)$"), "memory_mib": memory, "vcpus": cpus}, "os", "memory_mib", "vcpus")}, []string{"template"}, "Imported resource profile in the native savedtemplates.json registry")
	add("vm.template.delete", props{"confirm": Bool}, []string{"confirm"}, "Requested template absent, remaining registry entries verified")
	add("vm.settings.update", props{"service": pattern("^(enable|disable)$"), "disable_start": pattern("^(yes|no)$"), "shutdown_mode": pattern("^(shutdown|hibernate)$"), "shutdown_timeout": {Type: "integer", Minimum: 1, Maximum: 3600}, "usage": pattern("^(Y|N)$"), "usage_timer": {Type: "integer", Minimum: 1, Maximum: 3600}, "console": pattern("^(web|remote|both)$"), "rdp": pattern("^(yes|no)$")}, nil, "Persisted VM Manager fields and observed libvirtd process after emcmd apply")
	add("vm.console.open", props{"webui_host": webUIHost}, []string{"webui_host"}, "Graphical console handoff for the active UUID through the authenticated Unraid WebGUI")
	add("vm.usb.hotplug", props{"port": pattern("^[0-9]{1,3}-[0-9]{1,3}(\\.[0-9]{1,3}){0,6}$"), "attach": Bool}, []string{"port", "attach"}, "Live domain USB source verified by USB topology, vendor/product and bus/device address")
	add("vm.clone", props{"new_uuid": uuid, "name": name}, []string{"new_uuid", "name"}, "Offline clone with new UUID and independent verified disk copies")
	drive := pattern("^vd[a-z]{1,2}$")
	size := Schema{Type: "integer", Minimum: 1, Maximum: 16 << 20}
	add("vm.disk.create", props{"drive": drive, "size_mib": size, "format": pattern("^(raw|qcow2)$")}, []string{"drive", "size_mib", "format"}, "New image and offline domain attachment with matching format, target, path and virtual capacity")
	add("vm.disk.resize", props{"drive": drive, "size_mib": size}, []string{"drive", "size_mib"}, "Specified attached image grows to the requested virtual capacity")
	add("vm.disk.detach", props{"drive": drive}, []string{"drive"}, "Drive removed from the inactive domain, with the image retained")
	add("vm.disks.get", nil, nil, "Persistent disk targets, image formats and backing chains for the selected UUID")
	add("vm.external_snapshots.get", nil, nil, "Unraid VM Manager snapshot database entries for the selected UUID")
	for _, op := range []string{"create", "revert", "remove"} {
		snapshotName := externalVMName
		p := props{"name": snapshotName, "drive": externalVMDrive, "drives": array(externalVMDrive, 32), "confirm": Bool, "method": pattern("^(QEMU|ZFS|BTRFS)$")}
		if op == "create" || op == "revert" {
			p["memory"] = Bool
		}
		if op == "revert" {
			p["newer"] = array(snapshotName, 30)
			p["branch"] = snapshotName
		}
		if op == "remove" {
			p["delete_images"] = Bool
		}
		add("vm.external_snapshot."+op, p, []string{"name", "confirm"}, "Verify each authorized disk, the selected snapshot and the native VM definition after the requested operation")

	}
	driverISO := pattern(`^virtio-win-[0-9]+(\.[0-9]+){1,4}(-[0-9]+)?\.iso$`)
	add("vm.virtio.info", props{}, nil, "Selected VirtIO driver image, verified native ISO format and SHA-256")
	add("vm.virtio.download", props{"sha256": pattern("^[0-9a-f]{64}$"), "transfer_id": uuid}, []string{"sha256", "transfer_id"}, "Published official Fedora ISO after format, digest and on-disk verification")
	add("vm.virtio.cancel", props{"transfer_id": uuid}, []string{"transfer_id"}, "Matching transfer stopped and destination remains unpublished")
	add("vm.virtio.remove", props{"sha256": pattern("^[0-9a-f]{64}$"), "confirm": Bool}, []string{"sha256", "confirm"}, "Unused unselected driver ISO removed after all VM media references were checked")
	add("vm.virtio.select", props{"sha256": pattern("^[0-9a-f]{64}$")}, []string{"sha256"}, "Existing verified VirtIO driver ISO selected in the native VM Manager configuration")
	for i := range actions {
		a := &actions[i]
		switch a.ID {
		case "vm.disk.create", "vm.disk.resize", "vm.disk.detach":
			a.Requires = []string{"virsh", "qemu_img", "/boot/config"}
		case "vm.external_snapshot.create", "vm.external_snapshot.revert", "vm.external_snapshot.remove":
			a.Requires = []string{"virsh", "qemu_img", "/boot/config"}
		case "vm.virtio.remove", "vm.virtio.info", "vm.virtio.download", "vm.virtio.cancel", "vm.virtio.select":
			a.Target = "vm-media"
			a.Input.Properties["target"] = driverISO
			a.Requires = []string{"/boot/config"}
			if a.ID == "vm.virtio.remove" {
				a.Requires = append(a.Requires, "virsh")
			}
			if a.ID == "vm.virtio.info" {
				a.Effect = "read"
				a.Preflight = false
				a.Output = out
			}
		case "vm.template.import", "vm.template.delete":
			a.Target = "vm-template"
			a.Input.Properties["target"] = templateName
			a.Requires = []string{"/boot/config"}
		case "vm.template.save":
			a.Requires = []string{"virsh", "/boot/config"}
		case "vm.settings.update":
			a.Target = "host"
			a.Input.Properties["target"] = targetSchema("host")
			a.Input.Required = nil
			a.Requires = []string{"/boot/config", "/var/local/emhttp", "emcmd", "virsh"}
		case "vm.console.open":
			a.Effect = "exec"
		}
	}
	return actions
}

// VMExternalDrives accepts the original drive or the complete multi-disk set.
// Stable order makes grants and repeat observations independent of JSON order.
func VMExternalDrives(in map[string]any) ([]string, error) {
	single, hasSingle := in["drive"].(string)
	raw, hasList := in["drives"].([]any)
	if hasSingle == hasList {
		return nil, errors.New("provide drive or drives")
	}
	if hasSingle {
		return []string{single}, nil
	}
	drives := make([]string, len(raw))
	for i, v := range raw {
		d, ok := v.(string)
		if !ok {
			return nil, errors.New("invalid drive")
		}
		drives[i] = d
	}
	slices.Sort(drives)
	if len(drives) == 0 || len(slices.Compact(slices.Clone(drives))) != len(drives) {
		return nil, errors.New("invalid drive set")
	}
	return drives, nil
}
