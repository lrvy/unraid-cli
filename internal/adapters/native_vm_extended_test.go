package adapters

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func vmFixture(t *testing.T) NativeVMs {
	t.Helper()
	p, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	return NativeVMs{root: p}
}
func vmWriteFile(t *testing.T, n NativeVMs, path, body string) {
	t.Helper()
	p := n.vmPath(path)
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(body), 0600); e != nil {
		t.Fatal(e)
	}
}
func TestVMTemplatesPreserveRegistry(t *testing.T) {
	n := vmFixture(t)
	m := &managedGuest{state: "shut off", saved: vmModelXML(testDomain, "original")}
	n.tool = m.run
	const template = "User-new"
	vmWriteFile(t, n, vmRegistryPath, `{"User-existing":{"form":"Custom.form.php","overrides":{"custom":true}}}`)
	k := "vm-template:" + template
	for _, action := range []string{"vm.template.save", "vm.template.delete", "vm.template.import"} {
		in := map[string]any{"target": template}
		keys := []string{k}
		switch action {
		case "vm.template.save":
			in["target"] = testDomain
			in["name"] = template
			keys = []string{"vm:" + testDomain, k}
		case "vm.template.delete":
			in["confirm"] = true
		case "vm.template.import":
			in["template"] = map[string]any{"os": "windows", "memory_mib": float64(128), "vcpus": float64(4)}
		}
		r, e := n.Manage(WithGrant(t.Context(), action, keys), action, in)
		if e != nil || r.Ref != template {
			t.Fatalf("%s: %v", action, e)
		}
		rows, data, e := n.templateRegistry()
		if e != nil || !strings.Contains(string(rows["User-existing"]), "\"custom\": true") || r.Values["registry_digest"] != disk.Hash(data) {
			t.Fatal("registry readback mismatch")
		}
		_, exists := rows[template]
		if exists == (action == "vm.template.delete") {
			t.Fatal("wrong membership")
		}
		if exists {
			var record struct {
				Form, OS  string
				Overrides struct{ Domain struct{ Mem, VCPUs int } }
			}
			if json.Unmarshal(rows[template], &record) != nil || record.Form != "Custom.form.php" || record.Overrides.Domain.Mem <= 0 || record.Overrides.Domain.VCPUs <= 0 {
				t.Fatal(string(rows[template]))
			}
			if _, e = n.Manage(WithGrant(t.Context(), action, keys), action, in); !errors.Is(e, ErrNotApplied) {
				t.Fatal("existing registry entry overwritten")
			}
		}
	}
}

func TestVMNativeSettingsAndService(t *testing.T) {
	n := vmFixture(t)
	vmWriteFile(t, n, "/var/local/emhttp/var.ini", "fsState=\"Started\"\n")
	vmWriteFile(t, n, "/boot/config/domain.cfg", "SERVICE=\"enable\"\nEXTRA=\"keep me\"\n")
	const exe = "/usr/sbin/libvirtd"
	vmWriteFile(t, n, "/var/run/libvirt/libvirtd.pid", "321\n")
	if e := os.MkdirAll(n.vmPath("/proc/321"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(exe, n.vmPath("/proc/321/exe")); e != nil {
		t.Fatal(e)
	}
	active := true
	applied := 0
	n.tool = func(ctx context.Context, path string, a ...string) (string, error) {
		if path == virsh && slices.Equal(a, []string{"list", "--uuid"}) {
			if active {
				return testDomain, nil
			}
			return "", nil
		}
		if path == "/usr/local/sbin/emcmd" && slices.Equal(a, []string{"cmdStatus=Apply"}) {
			applied++
			return "", os.Remove(n.vmPath("/var/run/libvirt/libvirtd.pid"))
		}
		t.Fatalf("unexpected: %s %v", path, a)
		return "", nil
	}
	a := "vm.settings.update"
	in := map[string]any{"service": "disable", "usage": "N", "shutdown_timeout": float64(30)}
	ctx := WithGrant(t.Context(), a, []string{"host"})
	if _, e := n.Manage(ctx, a, in); !errors.Is(e, ErrNotApplied) || applied != 0 {
		t.Fatal("stopped running guest service")
	}
	active = false
	r, e := n.Manage(ctx, a, in)
	if e != nil || r.Values["observed_service"] != "stopped" || applied != 1 {
		t.Fatal(r, e)
	}
	got, e := regular(n.vmPath("/boot/config/domain.cfg"))
	if e != nil || !strings.Contains(string(got), "EXTRA=\"keep me\"") || r.Ref != disk.Hash(got) {
		t.Fatal("saved settings not verified")
	}
}

func TestVMNativeConsole(t *testing.T) {
	a := "vm.console.open"
	const name = "console + QA"
	const vnc = "<graphics type='vnc' port='5901' websocket='5701' passwd='hidden'/>"
	for _, tc := range []struct {
		graphics, authority, protocol, host, port string
	}{
		{vnc, "127.0.0.1:38080", "vnc", "127.0.0.1", "38080"},
		{vnc, "tower:443", "vnc", "tower", "443"},
		{vnc, "tower", "vnc", "tower", ""},
		{"<graphics type='spice' port='5903'/>", "tower:8443", "spice", "tower:8443", "/wsproxy/5903/"},
		{"<graphics type='vnc' port='5901' websocket='-1'/>", "tower", "", "", ""},
	} {
		in := map[string]any{"target": testDomain, "webui_host": tc.authority}
		m := &managedGuest{state: "running", saved: vmModelXML(testDomain, name)}
		m.live = strings.Replace(m.saved, "</devices>", tc.graphics+"</devices>", 1)
		n := NativeVMs{tool: m.run}
		r, e := n.Manage(WithGrant(t.Context(), a, []string{"vm:" + testDomain}), a, in)
		if tc.protocol == "" {
			if e == nil {
				t.Fatal("invalid console port")
			}
			continue
		}
		raw := r.Values["webui_path"]
		page, err := url.Parse(raw)
		if e != nil || err != nil || page.Host != "" || page.Scheme != "" || page.Fragment != "" ||
			page.Path != "/plugins/dynamix.vm.manager/"+tc.protocol+".html" || strings.Contains(raw, "hidden") ||
			r.Ref != testDomain || r.Values["protocol"] != tc.protocol || r.Values["authentication"] != "webui_session" {
			t.Fatalf("invalid %s handoff for %s: %v, %v", tc.protocol, tc.authority, r, e)
		}
		want := url.Values{"autoconnect": {"true"}, "host": {tc.host}, "port": {tc.port}}
		if tc.protocol == "vnc" {
			want.Set("path", "wsproxy/5701/")
			want.Set("resize", "scale")
		} else {
			want.Set("vmname", name)
		}
		if got := page.Query(); got.Encode() != want.Encode() {
			t.Fatalf("%s query for %s: %v, want %v", tc.protocol, tc.authority, got, want)
		}
	}
}

func TestVMConsoleIPv6Handoff(t *testing.T) {
	for _, graphics := range []string{"vnc", "spice"} {
		m := &managedGuest{state: "running", saved: vmModelXML(testDomain, "console VM")}
		m.live = strings.Replace(m.saved, "</devices>", "<graphics type='"+graphics+"' port='5901' websocket='5701'/></devices>", 1)
		n := NativeVMs{tool: m.run}
		for _, host := range []string{"[2001:db8::7]", "[2001:db8::7]:30443"} {
			result, _, err := n.console(t.Context(), testDomain, host)
			if err != nil {
				t.Fatal(err)
			}
			path, err := url.ParseRequestURI(result.Values["webui_path"])
			if err != nil {
				t.Fatal(err)
			}
			actualHost := path.Query().Get("host")
			if port := path.Query().Get("port"); graphics == "vnc" && port != "" {
				actualHost += ":" + port
			}
			if path.Host != "" || path.Path != "/plugins/dynamix.vm.manager/"+graphics+".html" ||
				actualHost != host || result.Ref != testDomain || result.Values["authentication"] != "webui_session" {
				t.Fatalf("wrong IPv6 console handoff for %s: %v", host, result)
			}
		}
	}
}

func TestVMConsoleBindsLiveEndpoint(t *testing.T) {
	const action = "vm.console.open"
	key := "vm:" + testDomain
	ctx := WithGrant(t.Context(), action, []string{key})
	in := map[string]any{"target": testDomain, "webui_host": "[2001:db8::7]:30443"}
	for _, tc := range []struct{ protocol, oldGraphics, newGraphics, newPath string }{
		{"vnc", "<graphics type='vnc' port='5902' websocket='5701'/>", "<graphics type='vnc' port='5902' websocket='5702'/>", "wsproxy/5702/"},
		{"spice", "<graphics type='spice' port='5903'/>", "<graphics type='spice' port='5904'/>", "/wsproxy/5904/"},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			m := &managedGuest{state: "running", saved: vmModelXML(testDomain, "console VM")}
			m.live = strings.Replace(m.saved, "<domain ", "<domain id='7' ", 1)
			m.live = strings.Replace(m.live, "</devices>", tc.oldGraphics+"</devices>", 1)
			n := NativeVMs{tool: m.run}
			planned, err := n.ManageVersion(ctx, action, key, in)
			if err != nil {
				t.Fatal(err)
			}
			m.live = strings.Replace(m.live, tc.oldGraphics, tc.newGraphics, 1)
			if result, err := n.Manage(ctx, action, in, planned); !errors.Is(err, ErrNotApplied) || result.Ref != "" {
				t.Fatal("old plan returned a handoff after the active endpoint changed")
			}
			replanned, err := n.ManageVersion(ctx, action, key, in)
			if err != nil || replanned == planned {
				t.Fatal("endpoint change must produce a fresh generation", err)
			}
			result, err := n.Manage(ctx, action, in, replanned)
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.ParseRequestURI(result.Values["webui_path"])
			if err != nil || u.Query().Get("path") != tc.newPath && u.Query().Get("port") != tc.newPath {
				t.Fatal("fresh plan returned the wrong console endpoint", result)
			}
			m.live = strings.Replace(m.live, "id='7'", "id='8'", 1)
			if result, err := n.Manage(ctx, action, in, replanned); !errors.Is(err, ErrNotApplied) || result.Ref != "" {
				t.Fatal("a restarted instance accepted an earlier console plan")
			}
			m.state = "shut off"
			if _, err := n.ManageVersion(ctx, action, key, in); err == nil {
				t.Fatal("stopped VM produced a console plan")
			}
		})
	}
}

func TestVMNativeUSBHotplug(t *testing.T) {
	n := vmFixture(t)
	const port = "1-3.2"
	base := "/sys/bus/usb/devices/" + port
	for k, v := range map[string]string{"/idVendor": "046d", "/idProduct": "1234", "/serial": "test-keyboard", "/busnum": "1", "/devnum": "9", ":1.0/bInterfaceClass": "03"} {
		vmWriteFile(t, n, base+k, v)
	}
	m := &managedGuest{state: "running", saved: vmModelXML(testDomain, "lab")}
	m.live = m.saved
	attached := ""
	n.tool = func(ctx context.Context, p string, argv ...string) (string, error) {
		if argv[0] == "attach-device" || argv[0] == "detach-device" {
			if argv[1] != testDomain || argv[3] != "--live" {
				t.Fatal("invalid USB arguments")
			}
			data, e := os.ReadFile(argv[2])
			if e != nil {
				return "", e
			}
			if argv[0] == "attach-device" {
				attached = string(data)
				m.live = strings.Replace(m.saved, "</devices>", attached+"</devices>", 1)
			} else {
				if string(data) != attached {
					t.Fatal("detaching different source")
				}
				m.live = m.saved
			}
			return "", nil
		}
		return m.run(ctx, p, argv...)
	}
	a := "vm.usb.hotplug"
	in := map[string]any{"target": testDomain, "port": port, "attach": true}
	ctx := WithGrant(t.Context(), a, []string{"vm:" + testDomain, "usb:" + port})
	for _, attach := range []bool{true, false} {
		in["attach"] = attach
		r, e := n.Manage(ctx, a, in)
		if e != nil || r.Values["vendor"] != "046d" || r.Values["product"] != "1234" {
			t.Fatal(r, e)
		}
	}
	vmWriteFile(t, n, base+":1.0/bInterfaceClass", "08")
	in["attach"] = true
	if _, e := n.Manage(ctx, a, in); !errors.Is(e, ErrNotApplied) {
		t.Fatal("claimed host storage interface")
	}
}

func TestVMOfflineCloneWithIndependentDisk(t *testing.T) {
	n := vmFixture(t)
	src := vmModelXML(testDomain, "source")
	src = strings.Replace(src, "<qemu:commandline/>", "", 1)
	i := strings.Index(src, "<disk ")
	j := strings.Index(src, "</disk>") + len("</disk>")
	src = src[:i] + "<disk type='file' device='disk'><driver name='qemu' type='raw'/><source file='/mnt/user/domains/source/vdisk1.img'/><target dev='vda'/></disk>" + src[j:]
	src = strings.Replace(src, "<name>", "<metadata><vmtemplate xmlns='http://unraid' os='linux'/></metadata><genid>c289dba7-20bc-4ad6-bf66-f8128c456006</genid><name>", 1)
	src = strings.Replace(src, "</devices>", "<disk type='file' device='cdrom'><driver type='raw'/><target dev='sda'/><readonly/></disk><audio id='1' type='none'/><console type='pty'/><channel type='unix'><target type='virtio' name='org.qemu.guest_agent.0'/></channel></devices>", 1)
	vmWriteFile(t, n, "/boot/config/domain.cfg", "DOMAINDIR=\"/mnt/user/domains/\"\n")
	body := strings.Repeat("\x00", 1<<20) + "disk-data"
	vmWriteFile(t, n, "/mnt/user/domains/source/vdisk1.img", body)
	defined := ""
	n.tool = func(ctx context.Context, p string, a ...string) (string, error) {
		switch a[0] {
		case "list":
			if defined != "" {
				return testDomain + "\n" + otherDomain, nil
			}
			return testDomain, nil
		case "domstate":
			return "shut off", nil
		case "dumpxml":
			if a[1] == testDomain {
				return src, nil
			}
			return defined, nil
		case "define":
			b, e := os.ReadFile(a[1])
			defined = string(b)
			return "accepted", e
		}
		return "", errTarget
	}
	a := "vm.clone"
	in := map[string]any{"target": testDomain, "new_uuid": otherDomain, "name": "independent"}
	ctx := WithGrant(t.Context(), a, []string{"vm:" + testDomain, "vm:" + otherDomain})
	original := src
	src = strings.Replace(src, "</devices>", "<filesystem/></devices>", 1)
	if _, e := n.Manage(ctx, a, in); !errors.Is(e, ErrNotApplied) {
		t.Fatal("unmapped host resource in clone")
	}
	src = original
	r, e := n.Manage(ctx, a, in)
	if e != nil || r.Ref != otherDomain || r.Values["disk_1_sha256"] != disk.Hash([]byte(body)) {
		t.Fatalf("clone=%+v, %v", r, e)
	}
	var d managedVMXML
	if xml.Unmarshal([]byte(defined), &d) != nil || d.Name != "independent" || d.UUID != otherDomain || len(d.Disks) != 2 || strings.Contains(defined, "c289dba7-20bc-4ad6-bf66-f8128c456006") {
		t.Fatal("clone XML invalid")
	}
	path := n.vmPath(d.Disks[0].Source.File)
	b, e := os.ReadFile(path)
	if e != nil || string(b) != body {
		t.Fatal("clone data")
	}
	vmWriteFile(t, n, "/mnt/user/domains/source/vdisk1.img", "changed")
	b, e = os.ReadFile(path)
	if e != nil || string(b) != body {
		t.Fatal("shared destination storage")
	}
	if _, e = n.Manage(ctx, a, in); !errors.Is(e, ErrNotApplied) {
		t.Fatal("clobbered existing clone")
	}
}

func TestVMNativeDiskLifecycle(t *testing.T) {
	n := vmFixture(t)
	m := &managedGuest{saved: vmModelXML(testDomain, "lab"), state: "shut off"}
	vmWriteFile(t, n, "/boot/config/domain.cfg", "DOMAINDIR=\"/mnt/user/domains/\"\n")
	if e := os.MkdirAll(n.vmPath("/mnt/user/domains"), 0700); e != nil {
		t.Fatal(e)
	}
	const drive = "vdc"
	source := "/mnt/user/domains/" + testDomain + "/vdc.raw"
	local := n.vmPath(source)
	node := "<disk type='file' device='disk'><driver type='raw'/><source file='" + source + "'/><target dev='vdc'/></disk>"
	n.tool = func(ctx context.Context, p string, a ...string) (string, error) {
		if p == qemuImg {
			switch a[0] {
			case "info":
				if !slices.Equal(a, []string{"info", "--output=json", "-f", "raw", local}) {
					t.Fatal(a)
				}
				s, e := os.Stat(local)
				if e != nil {
					return "", e
				}
				return fmt.Sprintf(`{"format":"raw","virtual-size":%d}`, s.Size()), nil
			case "create", "resize":
				if len(a) != 6 || !slices.Equal(a[1:5], []string{"-q", "-f", "raw", local}) {
					t.Fatal(a)
				}
				v, e := strconv.ParseInt(a[5], 10, 64)
				if e != nil {
					return "", e
				}
				return "", os.Truncate(local, v)
			}
		}
		switch a[0] {
		case "attach-disk":
			if !slices.Equal(a, []string{"attach-disk", testDomain, source, drive, "--sourcetype", "file", "--targetbus", "virtio", "--subdriver", "raw", "--config"}) {
				t.Fatal(a)
			}
			m.saved = strings.Replace(m.saved, "</devices>", node+"</devices>", 1)
			return "", nil
		case "detach-disk":
			if !slices.Equal(a, []string{"detach-disk", testDomain, drive, "--config"}) {
				t.Fatal(a)
			}
			m.saved = strings.Replace(m.saved, node, "", 1)
			return "", nil
		}
		return m.run(ctx, p, a...)
	}
	for _, action := range []string{"vm.disk.create", "vm.disk.resize", "vm.disk.detach"} {
		in := map[string]any{"target": testDomain, "drive": drive}
		switch action {
		case "vm.disk.create":
			in["format"] = "raw"
			in["size_mib"] = float64(1)
		case "vm.disk.resize":
			in["size_mib"] = float64(2)
		}
		ctx := WithGrant(t.Context(), action, []string{"vm:" + testDomain, "vm-disk:" + testDomain + "/" + drive})
		if _, e := n.Manage(WithGrant(t.Context(), action, []string{"vm:" + testDomain}), action, in); e == nil {
			t.Fatal("missing drive grant")
		}
		r, e := n.Manage(ctx, action, in)
		if e != nil || r.Values["attached"] != strconv.FormatBool(action != "vm.disk.detach") {
			t.Fatal(r, e)
		}
		s, e := os.Stat(local)
		if e != nil || r.Values["capacity_bytes"] != strconv.FormatInt(s.Size(), 10) {
			t.Fatal("disk readback false")
		}
		if action == "vm.disk.resize" {
			if _, e = n.Manage(ctx, action, in); !errors.Is(e, ErrNotApplied) {
				t.Fatal("did not reject non-growth")
			}
		}
	}
	m.saved = strings.Replace(m.saved, "</devices>", strings.Replace(node, "</disk>", "<backingStore><source file='/store/base.qcow2'/><backingStore/></backingStore></disk>", 1)+"</devices>", 1)
	Read, e := n.DiskConfiguration(t.Context(), testDomain)
	if e != nil || Read.Values["vdc.backing.0"] != "base.qcow2" || Read.Values["vdc.backing_depth"] != "1" {
		t.Fatal("chain missing")
	}
}

func TestVMSettingsPreservesNativeFileMetadata(t *testing.T) {
	n := vmFixture(t)
	const path = "/boot/config/domain.cfg"
	const original = `SERVICE="disable"
EMPTY=""
`
	vmWriteFile(t, n, path, original)
	file := n.vmPath(path)
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	initial, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	vmWriteFile(t, n, "/var/local/emhttp/var.ini", `fsState="Stopped"
`)
	n.tool = func(ctx context.Context, exe string, args ...string) (string, error) {
		if exe != "/usr/local/sbin/emcmd" || !slices.Equal(args, []string{"cmdStatus=Apply"}) {
			t.Fatal(exe, args)
		}
		return "", nil
	}
	action := "vm.settings.update"
	ctx := WithGrant(t.Context(), action, []string{"host"})
	for _, v := range []float64{4, 3} {
		res, err := n.Manage(ctx, action, map[string]any{"usage_timer": v})
		if err != nil || res.Values["observed_service"] != "stopped" {
			t.Fatal(res, err)
		}
		now, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		oldOwner, newOwner := initial.Sys().(*syscall.Stat_t), now.Sys().(*syscall.Stat_t)
		if now.Mode() != initial.Mode() || oldOwner.Uid != newOwner.Uid || oldOwner.Gid != newOwner.Gid {
			t.Fatal("native settings ownership or mode changed")
		}
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != original+`USAGETIMER="3"
` {
		t.Fatal(err, "settings did not preserve empty sibling or insert the timer")
	}
}
