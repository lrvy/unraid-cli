//go:build linux && amd64 && integration

package native_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNativeSystemManagement(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_SYSTEM_E2E") != "1" {
		t.Skip("set UNRAID_NATIVE_SYSTEM_E2E=1 inside the development guest")
	}
	release, err := os.ReadFile("/etc/unraid-version")
	kernel, kernelErr := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil || kernelErr != nil || !strings.HasSuffix(strings.TrimSpace(string(kernel)), "-Unraid") || !slices.Contains(strings.Split(strings.TrimSpace(string(release)), "\n"), `version="7.4.1"`) {
		t.Fatal("requires installed Unraid 7.4.1")
	}
	serials, err := exec.CommandContext(t.Context(), "lsblk", "-dn", "-o", "SERIAL").Output()
	if err != nil || !slices.Contains(strings.Fields(string(serials)), "DEVBOOT1") || !slices.Contains(strings.Fields(string(serials)), "DEVDATA1") {
		t.Fatal("requires the isolated development disks")
	}
	server := os.Getenv("UNRAID_NATIVE_URL")
	if server != "https://127.0.0.1:19445" {
		t.Fatal("requires the dedicated test agent on loopback port 19445")
	}
	token := os.Getenv("UNRAID_NATIVE_TOKEN_FILE")
	if token == "" {
		t.Fatal("requires a guest operator token file")
	}
	cli := os.Getenv("UNRAID_NATIVE_CLI")
	if cli == "" {
		cli = "unraid-cli"
	}
	call := func(t *testing.T, id string, input map[string]any, read any, targets ...string) {
		t.Helper()
		payload, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		args := []string{"--server", server, "--token-file", token, "--json", "call", id, "--input", string(payload)}
		if len(targets) > 0 {
			args = append(args, "--apply")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, cli, args...).Output()
		if err != nil {
			t.Fatalf("guest CLI failed for %s", id)
		}
		if len(targets) == 0 {
			if json.Unmarshal(out, read) != nil {
				t.Fatalf("invalid %s response", id)
			}
			return
		}
		var rec struct {
			ID, Action, Status string
			Targets            []string
			Results            []struct {
				Target, Status string
				Evidence       struct{ Ref string }
			}
		}
		if json.Unmarshal(out, &rec) != nil || rec.ID == "" || rec.Action != id || rec.Status != "succeeded" || len(rec.Results) != len(targets) {
			t.Fatalf("%s receipt failed", id)
		}
		slices.Sort(targets)
		slices.Sort(rec.Targets)
		if !slices.Equal(targets, rec.Targets) {
			t.Fatal("wrong authorized targets")
		}
		for _, row := range rec.Results {
			if row.Status != "succeeded" || row.Evidence.Ref == "" || !slices.Contains(targets, row.Target) {
				t.Fatalf("missing %s readback", id)
			}
		}
	}
	t.Run("host", func(t *testing.T) {
		testSystemReports(t, func(t *testing.T, id string, in map[string]any, out any) { call(t, id, in, out) })
		var out struct {
			Version string
			Release string `json:"unraid_version"`
		}
		call(t, "system.info.get", map[string]any{"target": "host"}, &out)
		if out.Version == "" || out.Release != "7.4.1" {
			t.Fatal("agent and guest versions are missing from system.info.get")
		}
	})
	t.Run("logs", func(t *testing.T) { testSystemLogFiles(t, call) })
	t.Run("notifications", func(t *testing.T) {
		path := "/tmp/notifications"
		cfg := persistedSchedule(t, "notify")
		if cfg["path"] != "" {
			path = cfg["path"]
		}
		if path != "/tmp/notifications" && path != "/boot/config/plugins/dynamix/notifications" {
			t.Fatal("unexpected notification store")
		}
		var nonce [8]byte
		rand.Read(nonce[:])
		event := "UnraidCli" + hex.EncodeToString(nonce[:])
		id := event + "_ticket.notify"
		unread, archive := filepath.Join(path, "unread", id), filepath.Join(path, "archive", id)
		for _, p := range []string{unread, archive} {
			if _, e := os.Lstat(p); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("fixture name in use")
			}
			t.Cleanup(func() {
				if e := os.Remove(p); e != nil && !errors.Is(e, os.ErrNotExist) {
					t.Error("fixture notification cleanup failed")
				}
			})
		}
		// The numeric delivery override selects only the local browser inbox.
		native := exec.CommandContext(t.Context(), "/usr/local/emhttp/webGui/scripts/notify", "-e", event, "-x", "-i", "normal 1")
		if err := native.Run(); err != nil {
			t.Fatal("guest notifier could not create the browser fixture")
		}
		original, err := os.ReadFile(archive)
		if err != nil || len(original) == 0 {
			t.Fatal("native archive record missing")
		}
		input := map[string]any{"target": id}
		target := "notification:" + id
		checkList := func(state, show string) {
			t.Helper()
			var out struct {
				Records []struct {
					ID, State string
					Values    map[string]string
				}
			}
			call(t, "system.notifications.list", map[string]any{"target": id, "state": state}, &out)
			if len(out.Records) != 1 || out.Records[0].ID != id || out.Records[0].State != state || out.Records[0].Values["event"] != event || out.Records[0].Values["show"] != show {
				t.Fatal("scoped notification differs from upstream")
			}
		}
		checkList("unread", "1")
		call(t, "system.notifications.hide", input, nil, target)
		st, err := os.Lstat(unread)
		if err != nil || st.Mode().Perm() != 0400 {
			t.Fatal("guest did not hide the unread record")
		}
		checkList("unread", "0")
		call(t, "system.notifications.archive", input, nil, target)
		after, err := os.ReadFile(archive)
		_, unreadErr := os.Lstat(unread)
		if err != nil || string(after) != string(original) || !errors.Is(unreadErr, os.ErrNotExist) {
			t.Fatal("guest archive transition failed")
		}
		checkList("archive", "1")
		call(t, "system.notifications.delete", input, nil, target)
		if _, e := os.Lstat(archive); !errors.Is(e, os.ErrNotExist) {
			t.Fatal("archive still exists")
		}
	})
	t.Run("tasks", func(t *testing.T) {
		// TaskQueue generates its own terminal error record for an unavailable
		// plugin command. The selected name cannot resolve to a guest program.
		const create = `$docroot='/usr/local/emhttp';
require "$docroot/plugins/dynamix/include/TaskQueue.php";
foreach (task_list() as $old) {
  if (!in_array($old['status'],['done','error'],true) || time() - ($old['finished'] ?: $old['created']) >= TASK_DONE_TTL-120) exit(1);
}
$name='unraid_cli_e2e_missing_'.bin2hex(random_bytes(16));
$t=task_create('docker',$name,'Unraid CLI acceptance','','',1,0);
if (!$t || $t['status']!=='error') exit(1);
echo $t['id'];`
		valid := regexp.MustCompile("^[a-f0-9]{1,64}$")
		ids := make([]string, 0, 3)
		const dir = "/var/local/emhttp/tasks"
		for range 3 {
			raw, e := exec.CommandContext(t.Context(), "/usr/bin/php", "-d", "short_open_tag=1", "-r", create).Output()
			id := strings.TrimSpace(string(raw))
			if e != nil || !valid.MatchString(id) || slices.Contains(ids, id) {
				t.Fatal("native queue did not create a unique terminal task")
			}
			ids = append(ids, id)
			t.Cleanup(func() {
				for _, ext := range []string{".json", ".log"} {
					if e := os.Remove(filepath.Join(dir, id+ext)); e != nil && !errors.Is(e, os.ErrNotExist) {
						t.Error("fixture task cleanup failed")
					}
				}
			})
		}
		for _, id := range ids {
			var out struct{ ID, Status, Type string }
			call(t, "system.tasks.get", map[string]any{"target": id}, &out)
			if out.ID != id || out.Status != "error" || out.Type != "docker" {
				t.Fatal("CLI task differs from native terminal record")
			}
		}
		var listed struct{ Items []struct{ ID string } }
		call(t, "system.tasks.list", map[string]any{"target": ids[0]}, &listed)
		if len(listed.Items) != 1 || listed.Items[0].ID != ids[0] {
			t.Fatal("scoped task list includes another task")
		}
		var log struct {
			File, Text string
			Truncated  bool
		}
		call(t, "system.tasks.log", map[string]any{"target": ids[0]}, &log)
		diskLog, e := os.ReadFile(filepath.Join(dir, ids[0]+".log"))
		if (e != nil && !errors.Is(e, os.ErrNotExist)) || log.File != ids[0] || log.Truncated || string(diskLog) != log.Text {
			t.Fatal("CLI task log differs from native log")
		}
		call(t, "system.tasks.clear", map[string]any{"targets": ids[:2]}, nil, "task:"+ids[0], "task:"+ids[1])
		for _, id := range ids[:2] {
			if _, e := os.Lstat(filepath.Join(dir, id+".json")); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("cleared task remains")
			}
		}
		if _, e := os.Lstat(filepath.Join(dir, ids[2]+".json")); e != nil {
			t.Fatal("sibling task was affected")
		}
		call(t, "system.tasks.dismiss", map[string]any{"target": ids[2]}, nil, "task:"+ids[2])
		if _, e := os.Lstat(filepath.Join(dir, ids[2]+".json")); !errors.Is(e, os.ErrNotExist) {
			t.Fatal("dismissed task remains")
		}
	})
}
