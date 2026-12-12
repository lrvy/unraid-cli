//go:build linux && amd64 && integration

package docker_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func requirePrivateInstalledEngine(t *testing.T) {
	t.Helper()
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		mustLive(t, err)
		return strings.TrimSpace(string(data))
	}
	if read("/etc/unraid-version") != `version="7.4.1"` || read("/sys/class/block/nvme0n1/device/serial") != "DEVBOOT1" {
		t.Fatal("installed Engine acceptance requires the designated 7.4.1 guest boot disk")
	}
	vpd, err := os.ReadFile("/sys/class/block/sda/device/vpd_pg80")
	if err != nil || len(vpd) < 5 || vpd[1] != 0x80 || string(bytes.TrimSpace(vpd[4:])) != "DEVDATA1" {
		t.Fatal("installed Engine acceptance requires the designated guest data disk")
	}
	const dir = "/run/unraid-cli-private-engine"
	nonce := read(dir + "/id")
	if !regexp.MustCompile(`^[0-9a-f-]{36}$`).MatchString(nonce) {
		t.Fatal("invalid private Engine identity")
	}
	for _, ns := range []string{"mnt", "net", "pid", "cgroup", "uts"} {
		current, err := os.Readlink("/proc/self/ns/" + ns)
		mustLive(t, err)
		host := read(filepath.Join(dir, ns))
		if !strings.HasPrefix(host, ns+":[") || current == host {
			t.Fatalf("Engine suite lacks private %s namespace", ns)
		}
	}
	if read(dir+"/root-id") != read("/boot/private-engine-id") {
		t.Fatal("missing disposable boot mount")
	}
	pid, err := strconv.Atoi(read(dir + "/dockerd.pid"))
	if err != nil || pid <= 1 {
		t.Fatal("invalid private Engine process")
	}
	binary, err := os.Stat("/proc/" + strconv.Itoa(pid) + "/exe")
	mustLive(t, err)
	release, err := os.Stat("/usr/bin/dockerd")
	mustLive(t, err)
	if !os.SameFile(binary, release) {
		t.Fatal("daemon is not the installed distribution Engine")
	}
	cmd := exec.Command("/usr/bin/docker", "--host=unix://"+dockerSocket, "info", "--format", "{{json .}}")
	var info struct {
		DockerRootDir, ServerVersion string
		Labels                       []string
	}
	body, err := cmd.Output()
	mustLive(t, err)
	mustLive(t, json.Unmarshal(body, &info))
	if info.ServerVersion != "29.8.2" || info.DockerRootDir != "/var/lib/docker/private-"+nonce ||
		!slices.Contains(info.Labels, "unraid-cli.private-devlab="+nonce) {
		t.Fatal("refusing unexpected Engine or data root")
	}
}
