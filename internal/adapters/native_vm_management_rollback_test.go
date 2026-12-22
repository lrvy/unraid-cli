package adapters

import (
	"context"
	"os"
	"testing"
)

// P1#5 (native_vm_management.go:394-404): after define accepts the new XML a
// failed readback or value check returned without restoring the previous
// definition, leaving the VM in a state this operation never confirmed.
func TestVMUpdateDefinitionFailureRestoresPreviousXML(t *testing.T) {
	for _, action := range []string{"vm.update", "vm.boot_order.update"} {
		t.Run(action, func(t *testing.T) {
			original := vmModelXML(testDomain, "lab")
			m := &managedGuest{saved: original, state: "shut off"}
			base := m.run
			var defines []string
			n := NativeVMs{tool: func(ctx context.Context, path string, a ...string) (string, error) {
				if path == virsh && a[0] == "define" {
					b, e := os.ReadFile(a[1])
					if e != nil {
						return "", e
					}
					defines = append(defines, string(b))
					if len(defines) == 1 {
						// libvirt accepts the new XML, then the readback
						// reports a state the verification rejects.
						if _, err := base(ctx, path, a...); err != nil {
							return "", err
						}
						m.state = "running"
						return "accepted", nil
					}
				}
				return base(ctx, path, a...)
			}}
			in := map[string]any{"target": testDomain}
			switch action {
			case "vm.update":
				in["memory_mib"] = float64(32)
				in["vcpus"] = float64(2)
			case "vm.boot_order.update":
				in["order"] = []any{"cdrom"}
			}
			ctx := WithGrant(t.Context(), action, []string{"vm:" + testDomain})
			if _, err := n.Manage(ctx, action, in); err == nil {
				t.Fatal("unverified definition must not be reported as applied")
			}
			if len(defines) != 2 || defines[1] != original {
				t.Fatalf("previous definition was not restored: defines=%d", len(defines))
			}
			if m.saved != original {
				t.Fatal("stored definition changed after the failed update")
			}
		})
	}
}

func TestVMCreateFailureDoesNotRedefine(t *testing.T) {
	// vm.create targets a UUID that must not exist yet: absent() proves
	// absence from `virsh list --all --uuid`, so the fake starts empty.
	m := &managedGuest{saved: "", state: "shut off", noEffect: true}
	var defines int
	base := m.run
	n := NativeVMs{tool: func(ctx context.Context, path string, a ...string) (string, error) {
		if path == virsh && a[0] == "define" {
			defines++
		}
		return base(ctx, path, a...)
	}}
	in := map[string]any{"target": testDomain, "name": "new-vm", "memory_mib": float64(64), "vcpus": float64(1), "graphics": "vnc", "cdrom": true}
	action := "vm.create"
	ctx := WithGrant(t.Context(), action, []string{"vm:" + testDomain})
	if _, err := n.Manage(ctx, action, in); err == nil {
		t.Fatal("create without effect must fail verification")
	} else {
		t.Logf("err=%v", err)
	}
	if defines != 1 {
		t.Fatalf("create performed extra defines: %d", defines)
	}
	if m.saved != "" {
		t.Fatal("failed create left a stored definition behind")
	}
}
