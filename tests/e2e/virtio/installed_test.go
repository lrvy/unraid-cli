//go:build linux && amd64 && integration

package virtio_test

import (
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestInstalledFedoraVirtIOTransferTLS(t *testing.T) {
	if os.Getenv("UNRAID_VM_FEDORA_E2E") != "1" {
		t.Skip("requires the installed guest's isolated VM fixture")
	}
	binDir := os.Getenv("UNRAID_VM_FEDORA_BINDIR")
	attempt := os.Getenv("VM_LAB_DIR")
	if !regexp.MustCompile(`^/var/tmp/unraid-cli-build/vm-sandbox\.[a-zA-Z0-9]{8}$`).MatchString(binDir) ||
		filepath.Dir(attempt) != binDir || !regexp.MustCompile(`^attempt\.[a-zA-Z0-9]{8}$`).MatchString(filepath.Base(attempt)) {
		t.Fatal("unexpected fixture path")
	}
	for _, ns := range []string{"mnt", "net", "pid"} {
		current, err := os.Readlink("/proc/self/ns/" + ns)
		outer := os.Getenv("VM_OUTER_" + strings.ToUpper(ns))
		if err != nil || outer == "" || current == outer {
			t.Fatal("expected private namespace", ns)
		}
	}
	version, err := os.ReadFile("/etc/unraid-version")
	if err != nil || strings.TrimSpace(string(version)) != `version="7.4.1"` {
		t.Fatal("unexpected installed Unraid release")
	}
	ips, err := net.DefaultResolver.LookupHost(t.Context(), archiveHost)
	if err != nil || !slices.Equal(ips, []string{"127.0.0.1"}) {
		t.Fatal("archive is not on guest loopback")
	}
	src := "/mnt/virtio-e2e-origin/virtio-win-0.1.285.iso"
	var fs syscall.Statfs_t
	info, err := os.Lstat(src)
	if err != nil || !info.Mode().IsRegular() || info.Size() != mediaBytes || syscall.Statfs(src, &fs) != nil || fs.Flags&1 == 0 {
		t.Fatal("expected the read-only Fedora ISO file")
	}
	dest, err := os.Stat(mediaDir)
	private, privateErr := os.Stat(filepath.Join(attempt, "media"))
	if err != nil || privateErr != nil || !os.SameFile(dest, private) {
		t.Fatal("media target must be the isolated attempt directory")
	}
	files, err := os.ReadDir(mediaDir)
	if err != nil || len(files) != 0 {
		t.Fatal("expected empty private media directory")
	}
	runFedoraTransfer(t, mediaBytes, src, binDir)
}
