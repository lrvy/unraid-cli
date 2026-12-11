//go:build linux && amd64

package adapters

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestNativeSystemDiagnosticSocketFilter(t *testing.T) {
	const flag = "UNRAID_TEST_DIAGNOSTIC_SOCKET_FILTER"
	if os.Getenv(flag) == "1" {
		for _, domain := range []int{syscall.AF_UNIX, syscall.AF_INET, syscall.AF_INET6, syscall.AF_PACKET} {
			fd, e := syscall.Socket(domain, syscall.SOCK_DGRAM, 0)
			if fd >= 0 {
				syscall.Close(fd)
			}
			if !errors.Is(e, syscall.EPERM) {
				t.Fatalf("unexpected socket policy for family %d: %v", domain, e)
			}
		}
		fd, e := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW, syscall.NETLINK_ROUTE)
		if e != nil {
			t.Fatalf("read-only route observation unavailable: %v", e)
		}
		syscall.Close(fd)
		return
	}
	const program = "/usr/bin/setpriv"
	help, e := exec.Command(program, "--help").Output()
	if e != nil || !bytes.Contains(help, []byte("--seccomp-filter")) {
		t.Skip("requires setpriv with raw seccomp filter support")
	}
	filter := filepath.Join(t.TempDir(), "collection.bpf")
	if e := os.WriteFile(filter, diagnosticSocketFilter(), 0600); e != nil {
		t.Fatal(e)
	}
	testExe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	cmd := exec.CommandContext(t.Context(), program, "--no-new-privs", "--seccomp-filter", filter, testExe, "-test.run=^TestNativeSystemDiagnosticSocketFilter$")
	cmd.Env = append(os.Environ(), flag+"=1")
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("collector network policy: %v %s", e, b)
	}
}
