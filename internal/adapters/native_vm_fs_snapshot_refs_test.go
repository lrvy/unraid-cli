package adapters

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVMFilesystemSnapshotNonDiskReferences(t *testing.T) {
	n := vmFixture(t)
	dir := "/mnt/cache/domains/" + testDomain
	vmWriteFile(t, n, dir+"/vda.raw", "data")
	if err := os.Symlink(n.vmPath(dir), n.vmPath("/alias")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body string
		refuse     bool
	}{
		{"user share NVRAM", "<os><nvram>/mnt/user/domains/" + testDomain + "/vda.raw</nvram></os>", true},
		{"adjacent share file", "<os><initrd>/mnt/cache/domains/another/initrd</initrd></os>", false},
		{"split firmware path", "<os><kernel>/mnt/cache/domains/<!-- part -->" + testDomain + "/kernel</kernel></os>", true},
		{"serial log", "<devices><serial type='file'><log file='" + dir + "/vda.raw'/></serial></devices>", true},
		{"aliased log that can be created", "<devices><parallel><source path='/alias/new'/></parallel></devices>", true},
		{"native side directory", "<os><loader>/mnt/user/domains/.unraid-cli-btrfs-" + testDomain + "-First/snapshot/vda.raw</loader></os>", true},
		{"parent share directory", "<memoryBacking><source path='/mnt/user/domains'/></memoryBacking>", true},
		{"escaped file URI", "<devices><serial><source path='file://localhost/mnt/user/domains/" + testDomain + "/%76da.raw'/></serial></devices>", true},
		{"ordinary selected disk", "<devices><disk type='file'><source file='" + dir + "/vda.raw'/><target dev='vda'/></disk></devices>", false},
		{"unrelated console", "<devices><serial type='file'><source path='/var/log/libvirt/serial.log'/></serial></devices>", false},
		{"disk mirror side file", "<devices><disk><mirror file='" + dir + "/mirror.raw'/></disk></devices>", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := n.fsSnapshotExtraRefs("<domain>"+tc.body+"</domain>", testDomain, dir)
			if (err != nil) != tc.refuse {
				t.Fatal(err)
			}
		})
	}
	// A dangling link could point at a file that will be created when the
	// VM starts. There is no proven disjoint filesystem identity.
	if err := os.Symlink(filepath.Join(n.root, "unresolved"), n.vmPath("/dangling")); err != nil {
		t.Fatal(err)
	}
	if n.fsSnapshotExtraRefs("<domain><os><loader>/dangling/new</loader></os></domain>", testDomain, dir) == nil {
		t.Fatal("accepted dangling alias")
	}
}
