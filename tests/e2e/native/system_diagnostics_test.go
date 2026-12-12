//go:build linux && amd64 && integration

package native_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNativeSystemDiagnosticsIsolation(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_SYSTEM_E2E") != "1" {
		t.Skip("requires the dedicated system development guest")
	}
	version, err := os.ReadFile("/etc/unraid-version")
	kernel, kerr := os.ReadFile("/proc/sys/kernel/osrelease")
	disks, derr := exec.CommandContext(t.Context(), "lsblk", "-dn", "-o", "SERIAL").Output()
	url := os.Getenv("UNRAID_NATIVE_URL")
	if err != nil || kerr != nil || derr != nil || !slices.Contains(strings.Fields(string(version)), `version="7.4.1"`) || !strings.HasSuffix(strings.TrimSpace(string(kernel)), "-Unraid") || !slices.Contains(strings.Fields(string(disks)), "DEVBOOT1") || !slices.Contains(strings.Fields(string(disks)), "DEVDATA1") || url != "https://127.0.0.1:19445" {
		t.Fatal("unexpected diagnostic acceptance guest")
	}
	token := os.Getenv("UNRAID_NATIVE_TOKEN_FILE")
	cli := os.Getenv("UNRAID_NATIVE_CLI")
	if cli == "" {
		cli = "unraid-cli"
	}
	if token == "" {
		t.Fatal("requires the guest operator token file")
	}

	// Upstream's newline conversion overwrites and unlinks this fixed path.
	// Keep any existing entry intact; otherwise create a canary exclusively.
	const canary = "/tmp/ntp.txt"
	f, e := os.OpenFile(canary, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
	if e == nil {
		owned, e := f.Stat()
		if e != nil {
			f.Close()
			t.Fatal(e)
		}
		t.Cleanup(func() {
			if st, e := os.Lstat(canary); e == nil && os.SameFile(owned, st) {
				if err := os.Remove(canary); err != nil {
					t.Error(err)
				}
			}
		})
		var marker [24]byte
		rand.Read(marker[:])
		_, e = f.Write(marker[:])
		closeErr := f.Close()
		if e != nil || closeErr != nil {
			t.Fatal("could not write private canary")
		}
	} else if !errors.Is(e, os.ErrExist) {
		t.Fatal(e)
	}
	stat, e := os.Lstat(canary)
	if e != nil || !stat.Mode().IsRegular() || stat.Size() > 4<<20 {
		t.Fatal("cannot verify existing temporary entry")
	}
	original, e := os.ReadFile(canary)
	if e != nil {
		t.Fatal(e)
	}
	flashFiles := func() []string {
		t.Helper()
		items, e := filepath.Glob("/boot/logs/*-diagnostics-*.zip")
		if e != nil {
			t.Fatal(e)
		}
		return items
	}
	before := flashFiles()
	nginx, e := os.ReadFile("/var/run/nginx.pid")
	if e != nil {
		t.Fatal(e)
	}
	initName, e := os.ReadFile("/proc/1/comm")
	if e != nil {
		t.Fatal(e)
	}
	ifaces, e := os.ReadDir("/sys/class/net")
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	run := func(args ...string) []byte {
		t.Helper()
		args = append([]string{"--server", url, "--token-file", token, "--json"}, args...)
		b, e := exec.CommandContext(ctx, cli, args...).Output()
		if e != nil {
			t.Fatalf("guest CLI %s failed: %v", args[5], e)
		}
		return b
	}
	var meta struct{ ID, Action, Filename, Target string }
	const action = "system.diagnostics.export"
	if json.Unmarshal(run("call", action, "--input", `{"target":"host"}`), &meta) != nil || meta.ID == "" || meta.Action != action || meta.Target != "host" || meta.Filename != "diagnostics.zip" {
		t.Fatal("invalid native diagnostic manifest")
	}
	out := filepath.Join(t.TempDir(), "diagnostics.zip")
	run("artifact", "get", meta.ID, "--out", out)
	st, e := os.Lstat(canary)
	after, readErr := os.ReadFile(canary)
	if e != nil || readErr != nil || !os.SameFile(stat, st) || !st.ModTime().Equal(stat.ModTime()) || sha256.Sum256(original) != sha256.Sum256(after) {
		t.Fatal("diagnostic collection changed the guest temporary entry")
	}
	pid, e := os.ReadFile("/var/run/nginx.pid")
	if e != nil || !bytes.Equal(nginx, pid) || !slices.Equal(before, flashFiles()) {
		t.Fatal("guest nginx or flash diagnostic archive inventory changed")
	}
	z, e := zip.OpenReader(out)
	if e != nil {
		t.Fatal("artifact is not a ZIP")
	}
	defer z.Close()
	entry := func(suffix string) string {
		t.Helper()
		for _, file := range z.File {
			if !strings.HasSuffix(file.Name, "/"+suffix) {
				continue
			}
			r, e := file.Open()
			if e != nil {
				t.Fatal(e)
			}
			b, e := io.ReadAll(io.LimitReader(r, 4<<20))
			r.Close()
			if e != nil || len(b) == 0 || uint64(len(b)) != file.UncompressedSize64 {
				t.Fatalf("invalid %s member", suffix)
			}
			return string(b)
		}
		t.Fatalf("missing %s member", suffix)
		return ""
	}
	if !strings.HasPrefix(entry("unraid-7.4.1.txt"), "7.4.1") || !strings.Contains(entry("unraid-agent-collection.txt"), "netlink") {
		t.Fatal("guest release or collection scope missing")
	}
	top := entry("system/top.txt")
	found := false
	for _, row := range strings.Split(top, "\n") {
		fields := strings.Fields(row)
		if len(fields) > 1 && fields[0] == "1" && fields[len(fields)-1] == strings.TrimSpace(string(initName)) {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("host PID 1 did not appear in the native process report")
	}
	netinfo := entry("system/ifconfig.txt")
	observed := map[string]bool{}
	for _, row := range strings.Split(netinfo, "\n") {
		cols := strings.Fields(row)
		if len(cols) > 0 {
			name, _, _ := strings.Cut(cols[0], "@")
			observed[name] = true
		}
	}
	for _, dev := range ifaces {
		if !dev.IsDir() && dev.Type()&os.ModeSymlink == 0 {
			continue
		} // e.g. bonding_masters
		index, e := os.ReadFile(filepath.Join("/sys/class/net", dev.Name(), "ifindex"))
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			t.Fatal(e)
		}
		if n, e := strconv.Atoi(strings.TrimSpace(string(index))); e != nil || n <= 0 {
			t.Fatal("invalid kernel ifindex")
		}
		if !observed[dev.Name()] {
			t.Fatalf("host interface %s missing in native network report", dev.Name())
		}
	}
}
