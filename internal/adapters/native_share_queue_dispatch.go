package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

const (
	enqueueSearch = "shares.jobs.enqueue"
	startSearch   = "shares.jobs.start"
)

type ShareQueueDispatch struct{ Generation, Job, Share, Source, Operation, Pattern, Path, ExpectedVersion, StateDir, RunID string }

func (r ShareQueueDispatch) keys() ([]string, error) {
	if r.Operation == "mkdir" {
		if safe(r.Share) && r.Source == "" && r.Pattern == "" && jobDigest.MatchString(r.Generation) && (r.Job == "" || jobDigest.MatchString(r.Job)) && catalog.ValidShareQueueDirectoryPath(r.Path) {
			return []string{"host", "share:" + r.Share}, nil
		}
		return nil, errTarget
	}
	if r.Path != "" || r.Operation != "search" || r.Pattern == "" || len(r.Pattern) > 128 || strings.Contains(r.Pattern, "/") || strings.IndexFunc(r.Pattern, unicode.IsControl) >= 0 || !jobDigest.MatchString(r.Generation) {
		return nil, errTarget
	}
	if r.Source == "flash_config" && r.Share == "" {
		return []string{"host"}, nil
	}
	if r.Source == "" && safe(r.Share) {
		return []string{"host", "share:" + r.Share}, nil
	}
	return nil, errors.New("expected one search source")
}

func queueDispatchReference(state, job, generation string) Reference {
	return Reference{Ref: job, Values: map[string]string{"state": state, "job": job, "generation": generation}}
}

type searchQueueRow struct {
	Action   int    `json:"action"`
	Title    string `json:"title"`
	Source   string `json:"source"`
	Target   string `json:"target"`
	Hardlink string `json:"H"`
	Sparse   string `json:"sparse"`
	Exist    string `json:"exist"`
	ZFS      string `json:"zfs"`
	Task     string `json:"task"`
}

func searchQueueLine(anchor, pattern string) []byte {
	b, _ := json.Marshal(searchQueueRow{Action: 15, Title: "Search", Source: anchor, Target: pattern, Exist: "--ignore-existing", Task: "Search"})
	return append(b, '\n')
}

type shareSearchSpool struct {
	dir, flash string
	mount      func(*os.File, string) error
	unmount    func(string) error
	lease      func(*os.File) (shareQueueLease, error)
	worker     func() (string, error)
}

func nativeSearchSpool() shareSearchSpool {
	return shareSearchSpool{dir: "/var/tmp", flash: "/boot/config", mount: mountSearchRoot, unmount: unmountSearchRoot, lease: acquireShareQueueLease, worker: nativeSearchWorker}
}
func (s shareSearchSpool) base() string { return filepath.Join(s.dir, ".unraid-cli-search") }

type searchManifest struct{ Share, Source, Pattern, Root, Mount string }

func (s shareSearchSpool) sourceFile(n NativeShares, r ShareQueueDispatch) (*os.File, string, error) {
	var root *os.Root
	var err error
	if r.Share != "" {
		rows, e := n.table("shares")
		if e != nil {
			return nil, "", e
		}
		active, e := shareNameStatus(slices.Collect(maps.Keys(rows)), r.Share)
		if e != nil || !active {
			return nil, "", errTarget
		}
		root, err = openShareDirectory(filepath.Join(n.mountPath(), "user"), r.Share, ".", n)
	} else {
		parent, e := os.OpenRoot(filepath.Dir(s.flash))
		if e != nil {
			return nil, "", e
		}
		defer parent.Close()
		info, e := parent.Lstat(filepath.Base(s.flash))
		if e != nil {
			return nil, "", e
		}
		root, err = pinNamedDirectory(parent, filepath.Base(s.flash), info)
	}
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	f, err := root.Open(".")
	if err != nil {
		return nil, "", err
	}
	id, err := searchRootIdentity(f)
	if err != nil {
		f.Close()
		return nil, "", err
	}
	return f, id, nil
}
func searchRootIdentity(f *os.File) (string, error) {
	info, err := f.Stat()
	if err != nil || !info.IsDir() {
		return "", errTarget
	}
	m, err := shareMountID(f)
	if err != nil {
		return "", err
	}
	st := info.Sys().(*syscall.Stat_t)
	return storageDigest([]uint64{m, uint64(st.Dev), uint64(st.Ino)}), nil
}
func (s shareSearchSpool) rootDir() error {
	if err := os.Mkdir(s.base(), 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return trustedSearchDir(s.base())
}
func trustedSearchDir(path string) error {
	st, err := os.Lstat(path)
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errTarget
	}
	return nil
}
func (s shareSearchSpool) jobDir(source string) (string, error) {
	d := filepath.Dir(source)
	id := filepath.Base(d)
	if len(id) != 36 || !safe(id) || filepath.Dir(d) != s.base() || source != filepath.Join(d, "root") {
		return "", errTarget
	}
	if err := trustedSearchDir(s.base()); err != nil {
		return "", err
	}
	return d, trustedSearchDir(d)
}
func searchSafeRead(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > limit || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errTarget
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return nil, errTarget
	}
	return b, err
}
func (r ShareQueueDispatch) sourcePath(mountDir, flash string) string {
	if r.Share != "" {
		return filepath.Join(mountDir, "user", r.Share)
	}
	return flash
}

// Control.php may use localized display labels and PHP's slash escaping.
// Never forward that JSON to the worker. Only import the exact search from
// the authorized root and recreate its command record from trusted fields.
func (r ShareQueueDispatch) nativeSearch(raw []byte, path string) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 9 {
		return false
	}
	for _, key := range []string{"action", "title", "source", "target", "H", "sparse", "exist", "zfs", "task"} {
		if _, ok := fields[key]; !ok {
			return false
		}
	}
	var row searchQueueRow
	if json.Unmarshal(raw, &row) != nil {
		return false
	}
	return row.Action == 15 && row.Source == path && row.Target == r.Pattern &&
		row.Hardlink == "" && row.Sparse == "" && row.ZFS == "" &&
		(row.Exist == "" || row.Exist == "--ignore-existing")
}

// An empty job path identifies a validated stock WebGUI search which needs
// a new private mount when the plan is applied. Planning remains read-only.
func (s shareSearchSpool) checkHead(raw []byte, n NativeShares, r ShareQueueDispatch, sourceID string) (string, error) {
	raw = bytes.TrimLeft(raw, " ")
	if disk.Hash(bytes.TrimSuffix(raw, []byte("\n"))) != r.Job {
		return "", errTarget
	}
	if r.nativeSearch(raw, r.sourcePath(n.mountPath(), s.flash)) {
		return "", nil
	}
	var row searchQueueRow
	if json.Unmarshal(raw, &row) != nil || !bytes.Equal(raw, searchQueueLine(row.Source, r.Pattern)) {
		return "", errTarget
	}
	job, err := s.jobDir(row.Source)
	if err != nil {
		return "", err
	}
	data, err := searchSafeRead(filepath.Join(job, "manifest"), 4096)
	if err != nil {
		return "", err
	}
	var saved searchManifest
	if json.Unmarshal(data, &saved) != nil || saved.Share != r.Share || saved.Source != r.Source || saved.Pattern != r.Pattern || saved.Root != sourceID {
		return "", errTarget
	}
	pinned, err := os.Open(row.Source)
	if err != nil {
		return "", err
	}
	defer pinned.Close()
	mounted, err := searchRootIdentity(pinned)
	if err != nil || mounted != saved.Mount {
		return "", errTarget
	}
	return job, nil
}
func (s shareSearchSpool) idle() error {
	for _, name := range []string{"file.manager.active", "file.manager.pid"} {
		if _, err := os.Lstat(filepath.Join(s.dir, name)); !errors.Is(err, fs.ErrNotExist) {
			return errTarget
		}
	}
	return nil
}
func (s shareSearchSpool) preflight(ctx context.Context, n NativeShares, action string, r ShareQueueDispatch) (string, error) {
	if _, err := r.keys(); err != nil {
		return "", err
	}
	if r.Operation == "mkdir" {
		if action == undoShareQueue {
			return managedMkdirCancelVersion(ctx, r.StateDir, n, r)
		}
		v, err := managedMkdirVersion(ctx, r.StateDir, n, action, r)
		if action == enqueueSearch || !errors.Is(err, errNoManagedMkdir) {
			return v, err
		}
		return s.mkdirVersion(ctx, n, action, r)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	q, err := readShareQueue(ctx, filepath.Join(s.dir, queueFileName))
	if err != nil || q.Generation != r.Generation {
		return "", errTarget
	}
	source, id, err := s.sourceFile(n, r)
	if err != nil {
		return "", err
	}
	defer source.Close()
	worker := ""
	switch action {
	case enqueueSearch:
		if r.Job != "" {
			return "", errTarget
		}
	case startSearch:
		worker, err = s.worker()
		if err != nil {
			return "", err
		}
		if s.idle() != nil {
			return "", errTarget
		}
		raw, err := searchSafeRead(filepath.Join(s.dir, queueFileName), queueReadLimit)
		if err != nil {
			return "", err
		}
		span, err := dispatchHead(q, raw, r)
		if err != nil {
			return "", err
		}
		if !span.tail {
			f, e := os.OpenFile(filepath.Join(s.dir, queueFileName), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
			if e != nil {
				return "", e
			}
			defer f.Close()
			if e = canMaskQueueRow(f, span); e != nil {
				return "", e
			}
		}
		if _, err = s.checkHead(raw[:span.end], n, r, id); err != nil {
			return "", err
		}
	default:
		return "", errTarget
	}
	return r.version(action, id, worker), nil
}
func (r ShareQueueDispatch) version(action, id, worker string) string {
	if r.Operation == "mkdir" {
		return storageDigest([]string{action, id, r.Operation, r.Share, r.Path, r.Generation, r.Job, worker})
	}
	return storageDigest([]string{action, id, r.Source, r.Share, r.Generation, r.Job, r.Pattern, worker})
}
func (n NativeShares) QueueDispatchVersion(ctx context.Context, action, key string, r ShareQueueDispatch) (string, error) {
	keys, err := r.keys()
	if err != nil || !slices.Contains(keys, key) {
		return "", errTarget
	}
	return nativeSearchSpool().preflight(ctx, n, action, r)
}
func (n NativeShares) DispatchQueue(ctx context.Context, action string, r ShareQueueDispatch) (Reference, error) {
	return nativeSearchSpool().dispatch(ctx, n, action, r)
}
func (s shareSearchSpool) dispatch(ctx context.Context, n NativeShares, action string, r ShareQueueDispatch) (Reference, error) {
	var err error
	if !r.authorized(ctx, action) {
		return Reference{}, ErrNotApplied
	}
	if v, e := s.preflight(ctx, n, action, r); e != nil || v != r.ExpectedVersion {
		err = errors.Join(errTarget, e)
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if err = s.rootDir(); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	unlock, err := lockSearchSpool(s.base())
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer unlock()
	if r.Operation == "mkdir" {
		if action == undoShareQueue {
			return cancelManagedMkdir(ctx, r.StateDir, r.RunID, n, r)
		}
		if action == enqueueSearch {
			return enqueueManagedMkdir(ctx, r.StateDir, r.RunID, n, r)
		}
		ref, e := startManagedMkdir(ctx, r.StateDir, r.RunID, n, r)
		if !errors.Is(e, errNoManagedMkdir) {
			return ref, e
		}
		return s.startQueuedMkdir(ctx, n, r)
	}
	if action == startSearch {
		return s.start(ctx, n, r)
	}
	return s.enqueue(ctx, n, r)
}

func queueRelocate(src, dst string) error {
	a, err := os.OpenRoot(filepath.Dir(src))
	if err != nil {
		return err
	}
	defer a.Close()
	b, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return err
	}
	defer b.Close()
	return renameShareFile(fileEndpoint{a, filepath.Base(src)}, fileEndpoint{b, filepath.Base(dst)}, true)
}
func (s shareSearchSpool) newAnchor(input *os.File, id string, r ShareQueueDispatch) (string, error) {
	job := filepath.Join(s.base(), disk.ID())
	root := filepath.Join(job, "root")
	if err := os.Mkdir(job, 0700); err != nil {
		return "", err
	}
	if err := os.Mkdir(root, 0700); err != nil {
		os.Remove(job)
		return "", err
	}
	if err := s.mount(input, root); err != nil {
		os.Remove(root)
		os.Remove(job)
		return "", err
	}

	pin, err := os.Open(root)
	if err != nil {
		s.clean(job)
		return "", err
	}
	mountID, err := searchRootIdentity(pin)
	pin.Close()
	if err != nil {
		s.clean(job)
		return "", err
	}
	m, _ := json.Marshal(searchManifest{r.Share, r.Source, r.Pattern, id, mountID})
	if err = os.WriteFile(filepath.Join(job, "manifest"), m, 0600); err != nil {
		s.clean(job)
		return "", err
	}
	return job, nil
}

func (s shareSearchSpool) enqueue(ctx context.Context, n NativeShares, r ShareQueueDispatch) (Reference, error) {
	input, id, err := s.sourceFile(n, r)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer input.Close()
	if r.version(enqueueSearch, id, "") != r.ExpectedVersion {
		return Reference{}, ErrNotApplied
	}
	job, err := s.newAnchor(input, id, r)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	keep := false
	defer func() {
		if !keep {
			s.clean(job)
		}
	}()
	root := filepath.Join(job, "root")
	raw := searchQueueLine(root, r.Pattern)
	qpath := filepath.Join(s.dir, queueFileName)
	q, err := readShareQueue(ctx, qpath)
	if err != nil || q.Generation != r.Generation {
		return Reference{}, ErrNotApplied
	}
	f, err := os.OpenFile(qpath, os.O_RDWR|os.O_APPEND|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		empty, _ := parseShareQueue(nil, "absent")
		if empty.Generation != r.Generation {
			return Reference{}, ErrNotApplied
		}
		tmp := filepath.Join(job, "new")
		if err = os.WriteFile(tmp, raw, 0600); err != nil {
			return Reference{}, errors.Join(ErrNotApplied, err)
		}
		if err = queueRelocate(tmp, qpath); err != nil {
			return Reference{}, errors.Join(ErrNotApplied, err)
		}
	} else if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	} else {
		defer f.Close()
		lease, e := s.lease(f)
		if e != nil {
			return Reference{}, errors.Join(ErrNotApplied, e)
		}
		defer lease.close()
		before, data, e := queueSnapshot(f, qpath)
		if e != nil || before.Generation != r.Generation || len(data)+len(raw) > queueReadLimit {
			return Reference{}, ErrNotApplied
		}
		e = lease.commit(func() error {
			if err := ctx.Err(); err != nil {
				return ErrNotApplied
			}
			count, err := f.Write(raw)
			if count == len(raw) && err == nil {
				keep = true
				return nil
			}
			if err == nil {
				err = io.ErrShortWrite
			}
			if count == 0 {
				return errors.Join(ErrNotApplied, err)
			}
			if rollback := f.Truncate(int64(len(data))); rollback == nil {
				return errors.Join(ErrNotApplied, err)
			} else {
				keep = true
				return errors.Join(err, rollback)
			}
		})
		if e != nil {
			return Reference{}, e
		}
		if e = f.Sync(); e != nil {
			return Reference{}, e
		}
	}
	keep = true
	q, err = readShareQueue(ctx, qpath)
	jid := disk.Hash(bytes.TrimSuffix(raw, []byte("\n")))
	if err != nil || len(q.Items) == 0 || q.Items[len(q.Items)-1].ID != jid {
		return Reference{}, errors.New("native search enqueue not observed")
	}
	return queueDispatchReference("queued", jid, q.Generation), nil
}

func (s shareSearchSpool) start(ctx context.Context, n NativeShares, r ShareQueueDispatch) (Reference, error) {
	qpath := filepath.Join(s.dir, queueFileName)
	f, err := os.OpenFile(qpath, os.O_RDWR|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer f.Close()
	lease, err := s.lease(f)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer lease.close()
	q, line, err := queueSnapshot(f, qpath)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	span, err := dispatchHead(q, line, r)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	source, id, err := s.sourceFile(n, r)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer source.Close()
	worker, err := s.worker()
	if err != nil || r.version(startSearch, id, worker) != r.ExpectedVersion {
		return Reference{}, ErrNotApplied
	}
	job, err := s.checkHead(line[:span.end], n, r, id)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if job == "" {
		job, err = s.newAnchor(source, id, r)
		if err != nil {
			return Reference{}, errors.Join(ErrNotApplied, err)
		}
		// sweep also handles a failed or interrupted publication. A private
		// claim must survive until its queued record is restored.
	}
	if _, err = os.Lstat(filepath.Join(job, "head-journal")); !errors.Is(err, fs.ErrNotExist) {
		return Reference{}, ErrNotApplied
	}
	prepared := filepath.Join(job, "prepared")
	claim := filepath.Join(job, "claim")
	active := filepath.Join(s.dir, "file.manager.active")
	// A separate trusted input for active guarantees that a WebGUI queue
	// pathname replacement can never activate an unauthorized record.
	canonical := searchQueueLine(filepath.Join(job, "root"), r.Pattern)
	if err = disk.Write(prepared, canonical); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	pendingFD, err := os.Open(prepared)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer pendingFD.Close()
	if !span.tail {
		if err = s.publishMulti(ctx, f, lease, job, q, line, span); err != nil {
			return Reference{}, err
		}
	} else {
		moved := false
		err = lease.commit(func() error {
			if ctx.Err() != nil || s.idle() != nil {
				return ErrNotApplied
			}
			if err := queueRelocate(qpath, claim); err != nil {
				return errors.Join(ErrNotApplied, err)
			}
			moved = true
			original, e := f.Stat()
			now, e2 := os.Lstat(claim)
			if e != nil || e2 != nil || !os.SameFile(original, now) {
				return errTarget
			}
			raw, e := io.ReadAll(io.NewSectionReader(f, 0, queueReadLimit+1))
			if e != nil || !bytes.Equal(raw, line) {
				return errTarget
			}
			return queueRelocate(prepared, active)
		})
		if err != nil {
			if moved {
				if recovery := queueRelocate(claim, qpath); recovery != nil {
					return Reference{}, errors.Join(err, errors.New("native queue claim retained for recovery"))
				}
			}
			_ = os.Remove(prepared)
			return Reference{}, errors.Join(ErrNotApplied, err)
		}
		// Only remove our captured queue inode. A concurrent enqueue may already
		// have established a new jobs file under the original name.
		if err = os.Remove(claim); err != nil {
			return Reference{}, err
		}
	}
	b, err := searchSafeRead(active, queueReadLimit)
	if err != nil || !bytes.Equal(b, canonical) {
		st, e := pendingFD.Stat()
		if e != nil || st.Sys().(*syscall.Stat_t).Nlink != 0 {
			return Reference{}, errors.New("native search publication not observed")
		}
		// The rename succeeded and the published inode has already been
		// unlinked. This proves publication, not the success of find.
	}
	after, err := readShareQueue(ctx, qpath)
	if err != nil {
		return Reference{}, err
	}
	if len(after.Items) < len(q.Items)-1 || !slices.Equal(q.Items[1:], after.Items[:len(q.Items)-1]) || slices.ContainsFunc(after.Items, func(j ShareQueuedJob) bool { return j.ID == r.Job }) {
		return Reference{}, errors.New("native search remains queued")
	}
	return queueDispatchReference("published", r.Job, after.Generation), nil
}

func (s shareSearchSpool) clean(job string) {
	if trustedSearchDir(job) != nil {
		return
	}
	root := filepath.Join(job, "root")
	if err := s.unmount(root); err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, fs.ErrNotExist) {
		return
	}
	// Never recursively remove a mount, even if cleanup races the worker.
	if err := os.Remove(root); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return
	}
	for _, name := range []string{"new", "manifest", "prepared"} {
		_ = os.Remove(filepath.Join(job, name))
	}
	_ = os.Remove(job)
}
