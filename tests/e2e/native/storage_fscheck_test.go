//go:build linux && amd64 && integration

package native_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type filesystemCheckReceipt struct {
	ID, Action, Status string
	Targets            []string
	Results            []struct {
		Target, Status string
		Evidence       struct {
			Ref    string
			Values map[string]string
		}
	}
}

// The operator supplies the stable ID of an existing disposable XFS array
// disk. The suite never transitions the array or asks the checker to repair.
func TestNativeDiskFilesystemCheck(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_FSCHECK_E2E") != "1" {
		t.Skip("requires the installed guest in array maintenance mode")
	}
	read := func(path string) string {
		t.Helper()
		b, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		return strings.TrimSpace(string(b))
	}
	if !slices.Contains(strings.Split(read("/etc/unraid-version"), "\n"), `version="7.4.1"`) || !strings.HasSuffix(read("/proc/sys/kernel/osrelease"), "-Unraid") {
		t.Fatal("requires installed Unraid 7.4.1")
	}
	cli, token, origin := os.Getenv("UNRAID_NATIVE_CLI"), os.Getenv("UNRAID_NATIVE_TOKEN_FILE"), os.Getenv("UNRAID_NATIVE_URL")
	endpoint, e := url.Parse(origin)
	if e != nil || endpoint.User != nil || endpoint.Scheme != "https" || endpoint.Path != "" || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		t.Fatal("invalid guest agent origin")
	}
	addr, e := netip.ParseAddr(endpoint.Hostname())
	if e != nil || !addr.IsLoopback() || token == "" {
		t.Fatal("guest loopback and a disk-scoped operator token are required")
	}
	if cli == "" {
		cli = "unraid-cli"
	}
	boot, serial, id := os.Getenv("TEST_BOOT_DISK"), os.Getenv("TEST_BOOT_SERIAL"), os.Getenv("UNRAID_NATIVE_FSCHECK_DISK")
	if !strings.HasPrefix(boot, "/dev/") || filepath.Clean(boot) != boot || serial == "" || id == "" {
		t.Fatal("missing expected test boot disk, boot serial or data disk ID")
	}
	s, e := exec.Command("/bin/lsblk", "-ndo", "SERIAL", boot).Output()
	if e != nil || strings.TrimSpace(string(s)) != serial {
		t.Fatal("wrong guest boot device")
	}
	const lookup = `$v=parse_ini_file("/var/local/emhttp/var.ini",false,INI_SCANNER_RAW); if ($v["startMode"]!=="Maintenance"||$v["fsState"]!=="Started") exit(1); $a=array_values(array_filter(parse_ini_file("/var/local/emhttp/disks.ini",true,INI_SCANNER_RAW), fn($d)=>($d["id"]??null)===$argv[1])); if(count($a)!==1||$a[0]["type"]!=="Data"||$a[0]["status"]!=="DISK_OK"||$a[0]["fsType"]!=="xfs"||$a[0]["fsStatus"]==="Mounted") exit(2); echo json_encode([$a[0]["deviceSb"],$a[0]["device"]],JSON_THROW_ON_ERROR);`
	selectDisk := func(t *testing.T) (string, string) {
		t.Helper()
		data, err := exec.Command("/usr/bin/php", "-r", lookup, "--", id).Output()
		var pair []string
		if err != nil || json.Unmarshal(data, &pair) != nil || len(pair) != 2 || pair[0] == "" || filepath.Base(pair[0]) != pair[0] || pair[1] == "" || filepath.Base(pair[1]) != pair[1] || "/dev/"+pair[1] == boot {
			t.Fatal("expected a distinct, unmounted disposable XFS array disk in maintenance mode")
		}
		return "/dev/" + pair[0], pair[1]
	}
	node, physical := selectDisk(t)
	key := "disk:" + id
	call := func(t *testing.T, args ...string) filesystemCheckReceipt {
		t.Helper()
		n, p := selectDisk(t)
		if n != node || p != physical {
			t.Fatal("disk binding changed")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, cli, append([]string{"--server", origin, "--token-file", token, "--json"}, args...)...)
		b, err := cmd.Output()
		if err != nil {
			t.Fatal("CLI call failed", err)
		}
		var r filesystemCheckReceipt
		if json.Unmarshal(b, &r) != nil || r.ID == "" || !slices.Equal(r.Targets, []string{key}) || len(r.Results) != 1 || r.Results[0].Target != key || r.Results[0].Status != r.Status || r.Results[0].Evidence.Ref != r.ID || r.Results[0].Evidence.Values["disk_id"] != id {
			t.Fatal("invalid scoped filesystem-check receipt")
		}
		return r
	}
	action := func(t *testing.T, verb string) filesystemCheckReceipt {
		t.Helper()
		in := map[string]string{"target": id}
		if verb == "start" {
			in["mode"] = "check"
		}
		data, _ := json.Marshal(in)
		want := "storage.disk.filesystem.check." + verb
		r := call(t, "call", want, "--input", string(data), "--apply")
		if r.Action != want {
			t.Fatal("incorrect filesystem-check action")
		}
		return r
	}
	log := "/var/lib/check/check.status." + id
	t.Run("completed", func(t *testing.T) {
		r := action(t, "start")
		for end := time.Now().Add(5 * time.Minute); r.Status == "running" && time.Now().Before(end); {
			time.Sleep(200 * time.Millisecond)
			r = call(t, "run", "lookup", r.ID)
		}
		v := r.Results[0].Evidence.Values
		if r.Status != "succeeded" || v["exit_code"] != "0" || read(log+".exit") != "0" || v["state"] != "finished" {
			t.Fatal("read-only native check did not finish cleanly")
		}
		file, e := os.Open(log)
		if e != nil {
			t.Fatal(e)
		}
		defer file.Close()
		st, e := file.Stat()
		if e != nil {
			t.Fatal(e)
		}
		size := st.Size()
		h := sha256.New()
		if _, e = io.Copy(h, io.NewSectionReader(file, max(int64(0), size-(64<<10)), min(size, int64(64<<10)))); e != nil {
			t.Fatal(e)
		}
		if v["log_bytes"] != strconv.FormatInt(size, 10) || v["log_tail_sha256"] != fmt.Sprintf("%x", h.Sum(nil)) {
			t.Fatal("receipt log fingerprint differs from native XFS output")
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		start := action(t, "start")
		if start.Status != "running" {
			t.Fatal("check must remain active long enough to exercise cancellation")
		}
		procs, e := filepath.Glob("/proc/[0-9]*/cmdline")
		if e != nil {
			t.Fatal(e)
		}
		var worker string
		for _, path := range procs {
			b, _ := os.ReadFile(path)
			if string(b) == strings.Join([]string{"/sbin/xfs_repair", "-n", node, ""}, "\x00") {
				if worker != "" {
					t.Fatal("multiple native XFS workers for fixture")
				}
				worker = path
			}
		}
		if worker == "" {
			t.Fatal("missing native XFS worker before cancellation")
		}
		stop := action(t, "cancel")
		if stop.Status != "succeeded" || stop.Results[0].Evidence.Values["state"] != "cancelled" || read(log+".exit") != "143" {
			t.Fatal("missing native XFS termination evidence")
		}
		b, _ := os.ReadFile(worker)
		if string(b) == strings.Join([]string{"/sbin/xfs_repair", "-n", node, ""}, "\x00") {
			t.Fatal("targeted worker remained active")
		}
		terminal := call(t, "run", "lookup", start.ID)
		if terminal.Status != "failed" || terminal.Results[0].Evidence.Values["exit_code"] != "143" {
			t.Fatal("original run did not record the interrupted checker's exit")
		}
	})
}
