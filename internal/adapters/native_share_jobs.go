package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const cancelShareJob = "shares.jobs.cancel"

var jobDigest = regexp.MustCompile("^[0-9a-f]{64}$")

type activeShareJob struct {
	Action int    `json:"action"`
	Source string `json:"source"`
	Target string `json:"target"`
}

var fileManagerOps = map[int]string{0: "mkdir", 1: "delete", 2: "rename", 3: "copy", 4: "move", 6: "delete", 7: "rename", 8: "copy", 9: "move", 11: "owner", 12: "permissions", 15: "search"}

// Both native status files live in a shared temporary directory. Only trust
// root-owned regular files and executable identity observed through procfs.
func jobRecord(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, errTarget
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errTarget
	}
	return data, nil
}

type shareJobState struct{ dir, proc string }
type observedShareJob struct {
	key, op, record string
	pid             int
	cancellable     bool
}

func nativeShareJobs() shareJobState { return shareJobState{"/var/tmp", "/proc"} }

func (s shareJobState) observe() (observedShareJob, error) {
	body, err := jobRecord(filepath.Join(s.dir, "file.manager.active"), 64<<10)
	if errors.Is(err, fs.ErrNotExist) {
		return observedShareJob{}, nil
	}
	if err != nil {
		return observedShareJob{}, err
	}
	var job activeShareJob
	if err = json.Unmarshal(body, &job); err != nil {
		return observedShareJob{}, err
	}
	op, ok := fileManagerOps[job.Action]
	if !ok || job.Source == "" {
		return observedShareJob{}, errTarget
	}
	record := hash(string(body))
	out := observedShareJob{op: op, key: record, record: record}
	pidBytes, err := jobRecord(filepath.Join(s.dir, "file.manager.pid"), 32)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil || pid < 2 {
		return out, errTarget
	}
	p := filepath.Join(s.proc, strconv.Itoa(pid))
	stat, err := os.ReadFile(filepath.Join(p, "stat"))
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	// comm in /proc/PID/stat is parenthesized and may contain spaces and ')'.
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return out, errTarget
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 20 {
		return out, errTarget
	}
	if fields[0] == "Z" {
		return out, nil
	}
	out.pid = pid
	out.key = storageDigest([]string{string(body), strconv.Itoa(pid), fields[19]})
	exe, err := os.Readlink(filepath.Join(p, "exe"))
	if err != nil {
		return out, nil
	}
	if !slices.Contains([]string{"/bin", "/usr/bin", "/usr/sbin", "/usr/local/bin", "/usr/local/sbin"}, filepath.Dir(exe)) {
		return out, nil
	}
	workerInfo, err := os.Stat(p)
	if err != nil || workerInfo.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return out, nil
	}
	name := filepath.Base(exe)
	eligible := map[string][]string{"mkdir": {"mkdir"}, "delete": {"find", "rm", "rsync", "bash", "sh"}, "rename": {"mv"}, "copy": {"rsync"}, "move": {"rsync", "mv", "find", "bash", "sh"}, "owner": {"chown"}, "permissions": {"chmod"}, "search": {"find"}}
	if !slices.Contains(eligible[op], name) {
		return out, nil
	}
	// Match the exact native status/error output inode, not a numeric PID or
	// worker name alone. The WebGUI also uses these streams for long jobs.
	for _, file := range []string{"file.manager.status", "file.manager.error"} {
		status, err := os.Lstat(filepath.Join(s.dir, file))
		if err != nil || !status.Mode().IsRegular() || status.Mode().Perm()&0022 != 0 || status.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			continue
		}
		for _, fd := range []string{"1", "2"} {
			st, err := os.Stat(filepath.Join(p, "fd", fd))
			if err == nil && os.SameFile(st, status) && writableJobFD(filepath.Join(p, "fdinfo", fd)) {
				out.cancellable = true
			}
		}
	}
	return out, nil
}

func writableJobFD(fdinfo string) bool {
	b, err := os.ReadFile(fdinfo)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "flags:"); ok {
			mode, err := strconv.ParseUint(strings.TrimSpace(v), 8, 64)
			return err == nil && mode&3 != 0
		}
	}
	return false
}

func (NativeShares) CurrentJob(ctx context.Context) (Fields, error) {
	job, err := nativeShareJobs().observe()
	if err != nil {
		return Fields{}, err
	}
	return job.fields(), ctx.Err()
}
func (job observedShareJob) fields() Fields {
	if job.op == "" {
		return Fields{map[string]string{"active": "no"}}
	}
	return Fields{map[string]string{"active": "yes", "job": job.key, "operation": job.op, "cancellable": strconv.FormatBool(job.cancellable)}}
}
func (NativeShares) JobVersion(ctx context.Context, id string) (string, error) {
	job, err := nativeShareJobs().observe()
	if err != nil || job.key != id || !job.cancellable {
		return "", errTarget
	}
	return job.key, ctx.Err()
}
func (NativeShares) CancelJob(ctx context.Context, id string) (Reference, error) {
	return nativeShareJobs().cancel(ctx, id, openShareJobProcess)
}

type shareJobProcess interface {
	terminate() error
	exited() (bool, error)
	close()
}

// A shell or rsync can exit before its children. The native worker launches
// every stage with the task's writable status or error stream. Hold those
// inodes across unlink and verify no writer survives the original task.
type nativeJobStreams struct {
	files []*os.File
	ids   []fs.FileInfo
}

func (s *nativeJobStreams) close() {
	for _, f := range s.files {
		f.Close()
	}
}

func (state shareJobState) pinStreams() (*nativeJobStreams, error) {
	out := &nativeJobStreams{}
	for _, name := range []string{"file.manager.status", "file.manager.error"} {
		f, err := os.OpenFile(filepath.Join(state.dir, name), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			out.close()
			return nil, err
		}
		out.files = append(out.files, f)
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			out.close()
			return nil, errTarget
		}
		out.ids = append(out.ids, info)
	}
	if len(out.ids) == 0 {
		return nil, errTarget
	}
	return out, nil
}

func (s *nativeJobStreams) writersRemain(proc string) (bool, error) {
	rows, err := os.ReadDir(proc)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if _, err = strconv.ParseUint(row.Name(), 10, 32); err != nil || !row.IsDir() {
			continue
		}
		busy, err := s.writes(filepath.Join(proc, row.Name()))
		if busy || err != nil {
			return busy, err
		}
	}
	return false, nil
}

func (s *nativeJobStreams) writes(process string) (bool, error) {
	for _, fd := range []string{"1", "2"} {
		info, err := os.Stat(filepath.Join(process, "fd", fd))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err != nil {
			return false, err
		}
		for _, id := range s.ids {
			if os.SameFile(id, info) && writableJobFD(filepath.Join(process, "fdinfo", fd)) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (s shareJobState) cancel(ctx context.Context, id string, open func(int) (shareJobProcess, error)) (Reference, error) {
	if err := authorize(ctx, cancelShareJob, "host"); err != nil || !jobDigest.MatchString(id) {
		return Reference{}, ErrNotApplied
	}
	job, err := s.observe()
	if err != nil || job.key != id || !job.cancellable {
		return Reference{}, ErrNotApplied
	}
	proc, err := open(job.pid)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer proc.close()
	streams, err := s.pinStreams()
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer streams.close()
	// Reobserve after pinning the Linux process handle. A replaced job and a
	// reused PID both invalidate this request before SIGTERM.
	again, err := s.observe()
	if err != nil || again != job || ctx.Err() != nil {
		return Reference{}, ErrNotApplied
	}
	writes, err := streams.writes(filepath.Join(s.proc, strconv.Itoa(job.pid)))
	if err != nil || !writes {
		return Reference{}, ErrNotApplied
	}
	if err = proc.terminate(); err != nil {
		return Reference{}, err
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		dead, err := proc.exited()
		if err != nil {
			return Reference{}, err
		}
		if dead {
			now, err := s.observe()
			if err == nil && (now.op == "" || now.record != job.record) {
				busy, err := streams.writersRemain(s.proc)
				if err != nil {
					return Reference{}, err
				}
				if !busy {
					return Reference{Ref: id, Values: map[string]string{"state": "stopped", "operation": job.op}}, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return Reference{}, ctx.Err()
		case <-deadline.C:
			return Reference{}, errors.New("native file manager has not confirmed job termination")
		case <-ticker.C:
		}
	}
}

func (f FakeShares) CurrentJob(ctx context.Context) (Fields, error) {
	defer f.locked("shares.jobs.active.get")()
	id := f.Tasks["file.manager.active"]
	if id == "" {
		return Fields{map[string]string{"active": "no"}}, nil
	}
	if f.Tasks[fakeQueueActive] == id {
		return (observedShareJob{op: "search", key: id}).fields(), nil
	}
	return Fields{map[string]string{"active": "yes", "job": id, "operation": "copy", "cancellable": "true"}}, nil
}
func (f FakeShares) JobVersion(ctx context.Context, id string) (string, error) {
	defer f.locked("version")()
	if !jobDigest.MatchString(id) || f.Tasks["file.manager.active"] != id || f.Tasks[fakeQueueActive] == id {
		return "", errTarget
	}
	return storageDigest([]string{id, f.Versions["host"]}), nil
}
func (f FakeShares) CancelJob(ctx context.Context, id string) (Reference, error) {
	if authorize(ctx, cancelShareJob, "host") != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.locked(cancelShareJob)()
	if f.Tasks["file.manager.active"] != id || f.Fail["host"] || f.Tasks[fakeQueueActive] == id {
		return Reference{}, ErrNotApplied
	}
	delete(f.Tasks, "file.manager.active")
	return Reference{Ref: id, Values: map[string]string{"state": "stopped", "operation": "copy"}}, nil
}
