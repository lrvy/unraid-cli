//go:build linux && amd64 && integration

package native_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/runs"
)

const taskQueuePrelude = `$docroot='/usr/local/emhttp';
require "$docroot/plugins/dynamix/include/TaskQueue.php";
$name=$argv[1];`

func TestNativeSystemTaskCancel(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_SYSTEM_E2E") != "1" {
		t.Skip("set UNRAID_NATIVE_SYSTEM_E2E=1 on the dedicated guest")
	}
	url := os.Getenv("UNRAID_NATIVE_URL")
	version, err := os.ReadFile("/etc/unraid-version")
	kernel, kernelErr := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil || !slices.Contains(strings.Fields(string(version)), `version="7.4.1"`) || kernelErr != nil || !strings.HasSuffix(strings.TrimSpace(string(kernel)), "-Unraid") || url != "https://127.0.0.1:19445" {
		t.Fatal("requires the isolated Unraid 7.4.1 guest agent on loopback port 19445")
	}
	serials, err := exec.CommandContext(t.Context(), "lsblk", "-dn", "-o", "SERIAL").Output()
	if err != nil || !slices.Contains(strings.Fields(string(serials)), "DEVBOOT1") || !slices.Contains(strings.Fields(string(serials)), "DEVDATA1") {
		t.Fatal("incorrect development guest disks")
	}
	token, cli := os.Getenv("UNRAID_NATIVE_TOKEN_FILE"), os.Getenv("UNRAID_NATIVE_CLI")
	if token == "" {
		t.Fatal("requires a local token file for system.tasks.cancel")
	}
	if cli == "" {
		cli = "unraid-cli"
	}

	dir, err := os.MkdirTemp("/usr/local/emhttp/plugins", "unraid-cli-task-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	scripts := filepath.Join(dir, "scripts")
	if err := os.Mkdir(scripts, 0700); err != nil {
		t.Fatal(err)
	}
	name := "unraid_cli_sleep_" + strings.ReplaceAll(disk.ID(), "-", "")
	// The marker identifies the payload separately from TaskQueue's group leader.
	const fixture = "#!/bin/sh\nprintf '%s\\n' \"$$\" > \"${0%/*}/started\" || exit 1\nexec /bin/sleep 60\n"
	if err := os.WriteFile(filepath.Join(scripts, name), []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	native := func(ctx context.Context, code string) ([]byte, error) {
		return exec.CommandContext(ctx, "/usr/bin/php", "-d", "short_open_tag=1", "-r", taskQueuePrelude+code, "--", name).Output()
	}

	// Cleanup also handles a failure after task_create commits the record but
	// before its caller receives the ID. Only this run's unique command and
	// title are eligible. TaskQueue validates the process birth time when
	// signalling, and we defer deletion until the group has exited.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		_, err := native(ctx, `
foreach(task_list() as $item) {
  if($item['type']!=='docker' || $item['cmd']!==$name || $item['title']!==$name) continue;
  $lock=task_type_lock('docker'); if(!$lock) exit(1);
  $t=task_read($item['id']);
  if($t && $t['type']==='docker' && $t['cmd']===$name && $t['title']===$name) {
    if(task_process_group_alive($t)) {
      task_signal_group($t,'TERM');
      if(!task_wait_group_exit($t,300)) exit(1);
    }
    task_delete($t['id']);
    if(is_file(task_path($t['id'])) || is_file(task_log($t['id']))) exit(1);
  }
  task_type_unlock($lock);
}`)
		if err != nil {
			t.Error("failed to clean up owned native task")
		}
	})
	// Creating a task starts the native daemon, which advances active queues
	// and prunes stale terminal records. Refuse both conditions before launch.
	data, err := native(t.Context(), `
foreach(task_list() as $old) {
  if(!in_array($old['status'],['done','error'],true)) exit(2);
  if(time() - ($old['finished'] ?: $old['created']) >= TASK_DONE_TTL-120) exit(2);
}
$t=task_create('docker',$name,$name,'','',1,0);
if(!$t || $t['status']!=='running') exit(1);
echo json_encode(['id'=>$t['id'],'pgrp'=>$t['pgrp'],'session'=>$t['session'],'pid'=>$t['pid'],'pid_start'=>$t['pid_start']]);`)
	if err != nil {
		t.Fatalf("could not create isolated task on quiescent queue: %v", err)
	}
	var task struct {
		ID, PID       string
		Pgrp, Session int
		Birth         string `json:"pid_start"`
	}
	if json.Unmarshal(data, &task) != nil || !regexp.MustCompile("^[0-9a-f]{1,64}$").MatchString(task.ID) || task.Pgrp <= 1 || strconv.Itoa(task.Pgrp) != task.PID || task.Session != task.Pgrp || task.Birth == "" {
		t.Fatal("native task did not report its process group")
	}
	until := time.Now().Add(8 * time.Second)
	var started bool
	for time.Now().Before(until) {
		b, _ := os.ReadFile(filepath.Join(scripts, "started"))
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		if pid > 1 {
			group, session, _, ok := cancelProcIdentity(t, pid)
			leaderGroup, _, birth, leaderOK := cancelProcIdentity(t, task.Pgrp)
			exe, _ := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "exe"))
			if ok && group == task.Pgrp && session == task.Session && leaderOK && leaderGroup == task.Pgrp && birth == task.Birth && filepath.Base(exe) == "sleep" {
				started = true
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !started {
		t.Fatal("sleep payload was not observed in its native task process group")
	}

	const action = "system.tasks.cancel"
	request := disk.ID()
	target := "task:" + task.ID
	call := func(args ...string) runs.Run {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
		defer cancel()
		args = append([]string{"--server", url, "--token-file", token, "--json"}, args...)
		out, err := exec.CommandContext(ctx, cli, args...).Output()
		if err != nil {
			t.Fatalf("CLI %s failed: %v", args[5], err)
		}
		var result runs.Run
		if json.Unmarshal(out, &result) != nil || result.ID == "" || result.RequestID != request || result.Action != action || !slices.Equal(result.Targets, []string{target}) || len(result.Results) != 1 || result.Results[0].Target != target || result.Results[0].Status != result.Status {
			t.Fatal("invalid scoped cancellation receipt")
		}
		return result
	}
	input, _ := json.Marshal(map[string]string{"target": task.ID})
	apply := []string{"call", action, "--input", string(input), "--apply", "--request-id", request}
	first := call(apply...)
	ref := func(r runs.Run) string {
		m, _ := r.Results[0].Evidence.(map[string]any)
		s, _ := m["ref"].(string)
		return s
	}
	if first.Status != "unknown" || ref(first) != task.ID+":aborting" {
		t.Fatalf("expected cancellation acknowledgement, received %q", first.Status)
	}

	var done runs.Run
	until = time.Now().Add(30 * time.Second)
	for time.Now().Before(until) {
		done = call("run", "lookup", request)
		if done.ID != first.ID {
			t.Fatal("lookup changed the cancellation run ID")
		}
		if done.Status == "succeeded" {
			break
		}
		if done.Status != "unknown" {
			t.Fatalf("unexpected cancellation status %q", done.Status)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if done.Status != "succeeded" || ref(done) != task.ID+":cancelled" {
		t.Fatal("cancellation was not observed within deadline")
	}
	stat, err := os.ReadFile(filepath.Join("/var/local/emhttp/tasks", task.ID+".json"))
	var record struct {
		ID, Status, Cmd, Title string
		Abort                  int64 `json:"abort_requested"`
		Finished               int64
	}
	if err != nil || json.Unmarshal(stat, &record) != nil || record.ID != task.ID || record.Cmd != name || record.Title != name || record.Status != "error" || record.Abort <= 0 || record.Finished < record.Abort {
		t.Fatal("native task lacks a terminal abort record")
	}
	processes, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range processes {
		pid, err := strconv.Atoi(p.Name())
		if err != nil {
			continue
		}
		pg, sid, _, alive := cancelProcIdentity(t, pid)
		if alive && pg == task.Pgrp && sid == task.Session {
			t.Fatal("cancelled process group still has a live member")
		}
	}
	replayed := call(apply...)
	if replayed.ID != done.ID || replayed.Status != done.Status || ref(replayed) != ref(done) {
		t.Fatal("cancellation replay did not return the persisted receipt")
	}
}

// Read Linux PID identity; parenthesized comm can contain spaces or ')'.
func cancelProcIdentity(t *testing.T, pid int) (group, session int, birth string, alive bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("cannot inspect process %d: %v", pid, err)
	}
	end := strings.LastIndexByte(string(b), ')')
	if end < 0 {
		t.Fatal("malformed process stat")
	}
	fields := strings.Fields(string(b[end+1:]))
	if len(fields) < 20 {
		t.Fatal("incomplete process stat")
	}
	if fields[0] == "Z" {
		return
	}
	group, e1 := strconv.Atoi(fields[2])
	session, e2 := strconv.Atoi(fields[3])
	if e1 != nil || e2 != nil {
		t.Fatal("malformed process group identity")
	}
	return group, session, fields[19], true
}
