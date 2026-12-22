package adapters

import (
	"context"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func vmModelXML(id, name string) string {
	return "<domain type='kvm' xmlns:qemu='urn:qemu'><name>" + name + "</name><uuid>" + id + "</uuid><memory unit='KiB'>65536</memory><currentMemory unit='KiB'>65536</currentMemory><vcpu placement='static'>1</vcpu><os><type>hvm</type><boot dev='hd'/></os><devices><disk type='file' device='cdrom'><target dev='sda'/></disk></devices><qemu:commandline/></domain>"
}

type managedGuest struct {
	saved, live, state, name string
	calls                    [][]string
	noEffect                 bool
}

// id returns the UUID of the saved definition so `virsh list --all --uuid`
// reports exactly the domains that exist in this fake.
func (m *managedGuest) id() string {
	var d managedVMXML
	if xml.Unmarshal([]byte(m.saved), &d) == nil && d.UUID != "" {
		return d.UUID
	}
	return testDomain
}

func (m *managedGuest) run(ctx context.Context, path string, a ...string) (string, error) {
	if path != virsh {
		return "", errTarget
	}
	m.calls = append(m.calls, slices.Clone(a))
	switch a[0] {
	case "list":
		// The list holds the UUIDs that exist; return the saved one.
		if id := m.id(); id != "" && m.saved != "" {
			return id, nil
		}
		return "", nil
	case "dominfo":
		if a[1] != testDomain {
			return "", errTarget
		}
		return "UUID: " + testDomain, nil
	case "domname":
		return m.name, nil
	case "domstate":
		return m.state, nil
	case "dumpxml":
		if a[1] != testDomain {
			return "", errTarget
		}
		if len(a) > 2 || m.live == "" {
			return m.saved, nil
		}
		return m.live, nil
	case "define":
		b, e := os.ReadFile(a[1])
		if e != nil {
			return "", e
		}
		if !m.noEffect {
			m.saved = string(b)
			m.state = "shut off"
		}
		return "accepted", nil
	case "undefine":
		if !m.noEffect {
			m.saved = ""
		}
		return "accepted", nil
	case "dompmsuspend":
		if !slices.Equal(a, []string{"dompmsuspend", testDomain, "disk"}) {
			return "", errTarget
		}
		m.state = "shut off"
		return "", nil
	case "change-media":
		if !m.noEffect {
			for _, p := range []*string{&m.live, &m.saved} {
				if a[3] == "--eject" {
					*p = strings.Replace(*p, "<source file='/mnt/user/isos/install.iso'/>", "", 1)
				} else {
					*p = strings.Replace(*p, "<target dev='sda'/>", "<source file='"+a[3]+"'/><target dev='sda'/>", 1)
				}
			}
		}
		return "", nil
	}
	return "", errTarget
}
func TestVMManagementDefinitions(t *testing.T) {
	for _, action := range []string{"vm.create", "vm.update", "vm.delete", "vm.boot_order.update", "vm.lifecycle.hibernate"} {
		t.Run(action, func(t *testing.T) {
			m := &managedGuest{saved: vmModelXML(testDomain, "lab"), state: "shut off"}
			n := NativeVMs{tool: m.run}
			in := map[string]any{"target": testDomain}
			switch action {
			case "vm.create":
				m.saved = ""
				in["name"] = "new VM"
				in["hypervisor"] = "qemu"
				in["cdrom"] = true
				in["graphics"] = "vnc"
				fallthrough
			case "vm.update":
				in["vcpus"] = float64(3)
				in["memory_mib"] = float64(256)
			case "vm.delete":
				in["confirm"] = true
			case "vm.boot_order.update":
				in["order"] = []any{"cdrom", "hd"}
			case "vm.lifecycle.hibernate":
				m.state = "running"
			}
			if _, err := n.Manage(WithGrant(t.Context(), action, []string{"vm:" + otherDomain}), action, in); err == nil || len(m.calls) != 0 {
				t.Fatal("sibling grant reached libvirt")
			}
			ctx := WithGrant(t.Context(), action, []string{"vm:" + testDomain})
			r, err := n.Manage(ctx, action, in)
			if err != nil || r.Ref != testDomain {
				t.Fatalf("management: %+v, %v", r, err)
			}
			switch action {
			case "vm.create", "vm.update":
				if r.Values["saved_vcpus"] != "3" || r.Values["saved_memory_kib"] != "262144" || r.Values["live_vcpus"] != "" || !strings.Contains(m.saved, "<uuid>"+testDomain+"</uuid>") {
					t.Fatal("incorrect configuration")
				}
				if action == "vm.update" && !strings.Contains(m.saved, "<qemu:commandline/>") {
					t.Fatal("lost extension")
				}
			case "vm.delete":
				if m.saved != "" || r.Values["definition"] != "absent" {
					t.Fatal("still defined")
				}
			case "vm.boot_order.update":
				if r.Values["saved_boot_order"] != "cdrom,hd" || !strings.Contains(m.saved, "<qemu:commandline/>") {
					t.Fatal("boot order or extension lost")
				}
			case "vm.lifecycle.hibernate":
				if r.Values["state"] != "shut off" {
					t.Fatal("missing power readback")
				}
			}
		})
	}
}
func TestVMManagementRejectsAcceptanceWithoutEffect(t *testing.T) {
	m := &managedGuest{saved: vmModelXML(testDomain, "lab"), state: "shut off", noEffect: true}
	n := NativeVMs{tool: m.run}
	for _, a := range []string{"vm.update", "vm.delete", "vm.boot_order.update"} {
		in := map[string]any{"target": testDomain}
		switch a {
		case "vm.update":
			in["memory_mib"] = float64(32)
			in["vcpus"] = float64(2)
		case "vm.delete":
			in["confirm"] = true
		case "vm.boot_order.update":
			in["order"] = []any{"cdrom"}
		}
		r, e := n.Manage(WithGrant(t.Context(), a, []string{"vm:" + testDomain}), a, in)
		if e == nil || errors.Is(e, ErrNotApplied) || r.Ref != "" {
			t.Fatal("accepted missing readback")
		}
	}
}
func TestVMManagementMediaAndActiveGeneration(t *testing.T) {
	m := &managedGuest{saved: vmModelXML(testDomain, "lab"), state: "running"}
	m.live = strings.Replace(m.saved, ">1</vcpu>", ">2</vcpu>", 1)
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	n := NativeVMs{tool: m.run, root: root}
	for p, content := range map[string]string{"/boot/config/domain.cfg": "MEDIADIR=\"/mnt/user/isos/\"\n", "/mnt/user/isos/install.iso": "fixture ISO"} {
		f := n.vmPath(p)
		if e = os.MkdirAll(filepath.Dir(f), 0700); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(f, []byte(content), 0600); e != nil {
			t.Fatal(e)
		}
	}
	read, e := n.Configuration(t.Context(), testDomain)
	if e != nil || read.Values["saved_vcpus"] != "1" || read.Values["live_vcpus"] != "2" {
		t.Fatal("saved/live values not distinguished")
	}
	a := "vm.cdrom.change"
	in := map[string]any{"target": testDomain, "drive": "sda", "iso": "install.iso"}
	key := "vm:" + testDomain
	if _, e = n.Manage(WithGrant(t.Context(), a, []string{key}), a, in); e == nil {
		t.Fatal("missing media grant")
	}
	gen, e := n.ManageVersion(t.Context(), a, key, in)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(n.vmPath("/mnt/user/isos/install.iso"), []byte("replacement-media"), 0600); e != nil {
		t.Fatal(e)
	}
	now, e := n.ManageVersion(t.Context(), a, key, in)
	if e != nil || gen == now {
		t.Fatal("replaced media retained generation")
	}
	r, e := n.Manage(WithGrant(t.Context(), a, []string{key, "vm-media:install.iso"}), a, in)
	if e != nil || r.Values["live_media"] != "install.iso" || r.Values["saved_media"] != "install.iso" {
		t.Fatalf("incorrect media: %+v, %v", r, e)
	}
	delete(in, "iso")
	r, e = n.Manage(WithGrant(t.Context(), a, []string{key}), a, in)
	if e != nil || r.Values["live_media"] != "ejected" {
		t.Fatal("eject", e)
	}
}
func TestVMScopedLogs(t *testing.T) {
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	m := &managedGuest{name: "same name"}
	n := NativeVMs{tool: m.run, root: root}
	f := n.vmPath("/var/log/libvirt/qemu/same name.log")
	if e = os.MkdirAll(filepath.Dir(f), 0700); e != nil {
		t.Fatal(e)
	}
	log := "-uuid " + otherDomain + "\nold sibling\n-uuid " + testDomain + " \\\n-secret invisible\nstarted\nready\n"
	if e = os.WriteFile(f, []byte(log), 0600); e != nil {
		t.Fatal(e)
	}
	got, e := n.Log(t.Context(), testDomain, 1)
	if e != nil || got.Values["text"] != "ready" {
		t.Fatal(got, e)
	}
	if e = os.WriteFile(f, []byte("-uuid "+otherDomain+"\nsibling\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = n.Log(t.Context(), testDomain, 1); e == nil {
		t.Fatal("exposed wrong incarnation")
	}
}
func TestVMRestartRequiresScopedRebootEvent(t *testing.T) {
	for _, power := range []string{"vm.lifecycle.restart", "vm.lifecycle.reset"} {
		for _, event := range []string{"event 'reboot' for domain 'lab'\nevents received: 1", "event 'reboot' for domain 'sibling'", "events received: 0"} {
			started := make(chan struct{})
			n := NativeVMs{tool: func(ctx context.Context, p string, a ...string) (string, error) {
				switch a[0] {
				case "domname":
					return "lab", nil
				case "domstate":
					return "running", nil
				case "event":
					if !slices.Equal(a, []string{"event", "--domain", testDomain, "--event", "reboot", "--timeout", "25"}) {
						return "", errTarget
					}
					close(started)
					return event, nil
				case "reboot", "reset":
					if (power == "vm.lifecycle.reset") != (a[0] == "reset") {
						return "", errTarget
					}
					<-started
					return "", nil
				}
				return "", errTarget
			}}
			r, e := n.managePower(t.Context(), testDomain, power)
			if event[0:4] == "even" && strings.Contains(event, "'lab'") {
				if e != nil || r.Values["event"] != "reboot" {
					t.Fatal("missing reboot", e)
				}
			} else if e == nil {
				t.Fatal("running state alone confirmed reboot")
			}
		}
	}
}
