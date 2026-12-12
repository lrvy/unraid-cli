package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

type SystemTask struct {
	ID             string `json:"id"`
	Type           string `json:"type"`
	Status         string `json:"status"`
	Created        int64  `json:"created"`
	Finished       int64  `json:"finished,omitempty"`
	AbortRequested int64  `json:"abort_requested,omitempty"`
}

const taskDir = "/var/local/emhttp/tasks"

var nativeTaskID = regexp.MustCompile("^[a-f0-9]{1,64}$")
var ErrSystemTaskPending = errors.New("native task cancellation pending")

// TaskQueue owns the process-group identity and serializes its state transitions
// under the per-type lock. The command accepts no executable or process ID.
const taskControlPHP = `$docroot='/usr/local/emhttp';
require "$docroot/plugins/dynamix/include/TaskQueue.php";
[$id,$verb]=array_slice($argv,1);
$t=task_read($id);
if (!$t || !in_array($t['type'],TASK_TYPES,true)) exit(1);
$lock=task_type_lock($t['type']); if (!$lock) exit(1);
$t=task_read($id); if (!$t) exit(1);
$state=$t['status'];
if ($verb==='dismiss' && in_array($state,['done','error'],true)) {
  task_delete($id); $reply='removed';
} elseif ($verb==='cancel' && $state==='queued') {
  task_delete($id); $reply='removed';
} elseif ($verb==='cancel' && $state==='running') {
  $t['status']='aborting'; $t['abort_requested']=time();
  if (!task_write($t)) exit(1);
  task_signal_group($t,'TERM'); $reply='aborting';
} elseif ($verb==='cancel' && $state==='aborting') { $reply='aborting'; }
elseif ($verb==='observe' && $state==='error' && !empty($t['abort_requested']) && !task_process_group_alive($t)) {$reply='cancelled';}
else {exit(1);}
task_type_unlock($lock);
if ($reply==='aborting') task_daemon_start();
if ($verb!=='observe') task_publish();
echo $reply;`

func (n NativeSystem) taskRecord(id string) (SystemTask, []byte, error) {
	if !nativeTaskID.MatchString(id) {
		return SystemTask{}, nil, errTarget
	}
	b, e := systemFile(n.path(filepath.Join(taskDir, id+".json")), 1<<20)
	if e != nil {
		return SystemTask{}, nil, e
	}
	var t SystemTask
	if json.Unmarshal(b, &t) != nil || t.ID != id || !slices.Contains([]string{"plugins", "vmaction", "docker"}, t.Type) || !slices.Contains([]string{"queued", "running", "aborting", "done", "error"}, t.Status) {
		return SystemTask{}, nil, errTarget
	}
	return t, b, nil
}
func (n NativeSystem) Tasks(ctx context.Context, id string) (List[SystemTask], error) {
	out := List[SystemTask]{Items: []SystemTask{}}
	if id != "" {
		t, _, e := n.taskRecord(id)
		if e != nil {
			return out, e
		}
		out.Items = append(out.Items, t)
		return out, nil
	}
	entries, e := os.ReadDir(n.path(taskDir))
	if errors.Is(e, fs.ErrNotExist) {
		return out, nil
	}
	if e != nil {
		return out, e
	}
	for _, f := range entries {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		id, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok || !nativeTaskID.MatchString(id) || !f.Type().IsRegular() {
			continue
		}
		t, _, e := n.taskRecord(id)
		if errors.Is(e, fs.ErrNotExist) {
			continue
		}
		if e != nil {
			return out, e
		}
		out.Items = append(out.Items, t)
	}
	slices.SortFunc(out.Items, func(a, b SystemTask) int {
		if a.Created < b.Created {
			return -1
		}
		if a.Created > b.Created {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}
func (n NativeSystem) TaskLog(ctx context.Context, id string) (SystemLogText, error) {
	if _, _, e := n.taskRecord(id); e != nil {
		return SystemLogText{}, e
	}
	path := n.path(filepath.Join(taskDir, id+".log"))
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(e, fs.ErrNotExist) {
		return SystemLogText{File: id}, nil
	}
	if e != nil {
		return SystemLogText{}, e
	}
	defer f.Close()
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); e != nil {
		return SystemLogText{}, e
	}
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() {
		return SystemLogText{}, errTarget
	}
	const limit = 128 << 10
	off := max(int64(0), st.Size()-limit)
	b, e := io.ReadAll(io.NewSectionReader(f, off, limit))
	if e != nil {
		return SystemLogText{}, e
	}
	return SystemLogText{id, string(b), off > 0}, ctx.Err()
}
func (n NativeSystem) controlTask(ctx context.Context, id, verb string) (Reference, error) {
	out, e := n.tool.run(ctx, "/usr/bin/php", "-d", "short_open_tag=1", "-r", taskControlPHP, "--", id, verb)
	if e != nil {
		return Reference{}, e
	}
	t, _, e := n.taskRecord(id)
	if out == "removed" && errors.Is(e, fs.ErrNotExist) {
		return Reference{Ref: id + ":absent"}, nil
	}
	if verb == "cancel" && out == "aborting" && e == nil && t.AbortRequested > 0 && (t.Status == "aborting" || t.Status == "error") {
		return Reference{Ref: id + ":aborting"}, ErrSystemTaskPending
	}
	return Reference{}, errTarget
}
func (n NativeSystem) TaskCancelled(ctx context.Context, id string) (bool, error) {
	t, _, e := n.taskRecord(id)
	if e != nil || t.Status != "error" || t.AbortRequested <= 0 {
		return false, e
	}
	out, e := n.tool.run(ctx, "/usr/bin/php", "-d", "short_open_tag=1", "-r", taskControlPHP, "--", id, "observe")
	return e == nil && out == "cancelled", e
}
func (f FakeSystem) Tasks(ctx context.Context, id string) (List[SystemTask], error) {
	defer f.locked("systemTasks")()
	out := List[SystemTask]{Items: []SystemTask{}}
	for _, t := range f.SystemTasks {
		if id == "" || id == t.ID {
			out.Items = append(out.Items, t)
		}
	}
	if id != "" && len(out.Items) == 0 {
		return out, errTarget
	}
	return out, nil
}
func (f FakeSystem) TaskLog(ctx context.Context, id string) (SystemLogText, error) {
	defer f.locked("taskLog")()
	if _, ok := f.SystemTasks[id]; !ok {
		return SystemLogText{}, errTarget
	}
	return SystemLogText{File: id, Text: f.SystemLogs[id]}, nil
}
func (f FakeSystem) TaskCancelled(ctx context.Context, id string) (bool, error) {
	defer f.locked("taskCancelled")()
	t := f.SystemTasks[id]
	return t.Status == "error" && t.AbortRequested > 0, nil
}
