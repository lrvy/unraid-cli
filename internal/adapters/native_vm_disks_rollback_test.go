package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A vm.disk.create that fails after the image was written or the disk was
// attached must not leave the image file or the new domain directory behind.
func TestVMDiskCreateFailureCleansUp(t *testing.T) {
	for _, failAt := range []string{"qemu-img", "attach", "capacity"} {
		t.Run(failAt, func(t *testing.T) {
			n := vmFixture(t)
			m := &managedGuest{state: "shut off", saved: vmModelXML(testDomain, "lab")}
			vmWriteFile(t, n, "/boot/config/domain.cfg", "DOMAINDIR=\"/mnt/user/domains/\"\n")
			if e := os.MkdirAll(n.vmPath("/mnt/user/domains"), 0700); e != nil {
				t.Fatal(e)
			}
			const drive = "vdc"
			source := "/mnt/user/domains/" + testDomain + "/vdc.raw"
			local := n.vmPath(source)
			dir := n.vmPath("/mnt/user/domains/" + testDomain)
			base := m.run
			n.tool = func(ctx context.Context, p string, a ...string) (string, error) {
				if p == qemuImg {
					switch a[0] {
					case "create":
						if failAt == "qemu-img" {
							return "", errors.New("disk full")
						}
						v, e := strconv.ParseInt(a[5], 10, 64)
						if e != nil {
							return "", e
						}
						return "", os.Truncate(local, v)
					case "info":
						if failAt == "capacity" {
							return `{"format":"raw","virtual-size":1}`, nil
						}
						s, e := os.Stat(local)
						if e != nil {
							return "", e
						}
						return fmt.Sprintf(`{"format":"raw","virtual-size":%d}`, s.Size()), nil
					}
				}
				if a[0] == "attach-disk" {
					if failAt == "attach" {
						return "", errors.New("virsh attach failed")
					}
					m.saved = strings.Replace(m.saved, "</devices>",
						"<disk type='file' device='disk'><driver type='raw'/><source file='"+source+"'/><target dev='"+drive+"'/></disk></devices>", 1)
					return "", nil
				}
				if a[0] == "detach-disk" && !slices.Contains(a, drive) {
					t.Fatal(a)
				}
				return base(ctx, p, a...)
			}
			action := "vm.disk.create"
			in := map[string]any{"target": testDomain, "drive": drive, "format": "raw", "size_mib": float64(1)}
			ctx := WithGrant(t.Context(), action, []string{"vm:" + testDomain, "vm-disk:" + testDomain + "/" + drive})
			if _, e := n.Manage(ctx, action, in); e == nil {
				t.Fatal("expected the injected failure to fail the create")
			}
			if _, e := os.Lstat(local); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("failed create left the image file", e)
			}
			if _, e := os.Lstat(dir); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("failed create left the domain directory", e)
			}
		})
	}
}
