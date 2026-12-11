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
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/disk"
)

type mkdirObject struct{ Mount, Dev, Ino uint64 }
type mkdirIntent struct {
	CancelRun, CancelGeneration, CancelResult, CancelReceiptGeneration                                                              string
	Tombstone                                                                                                                       mkdirObject
	Purpose, ConsumerRun, ConsumerGeneration, OfferGeneration, OfferReceiptGeneration, OfferReceiptState, ConsumerReceiptGeneration string
	OfferObject, OfferEmpty                                                                                                         mkdirObject
	QueueObject                                                                                                                     mkdirObject
	Outcome                                                                                                                         string
	Run, ID, Nonce, Boot, Share, Relative, Version, Worker, Generation, Job, RowHash, Phase, MountID                                string
	Root, Parent, Stage, AnchorJob, AnchorWork, Clone, SpoolJob, Prepared, Leaf                                                     mkdirObject
	Receipt                                                                                                                         Reference
}
type mkdirIntentJournal struct {
	rec    mkdirIntent
	dir    *os.Root
	lock   *os.File
	failed bool
	boot   func() (string, error)
	mark   func(*os.File, string) error
	has    func(*os.File, string) (bool, error)
}
type durableQueuedMkdir struct {
	pending *os.File
	j       *mkdirIntentJournal
	tx      *mkdirBoundStage
	n       NativeShares
	r       queuedMkdirRuntime
}

var mkdirUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func mkdirBoot() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(b))
	if !mkdirUUID.MatchString(id) {
		return "", errTarget
	}
	return id, nil
}
func mkdirFileObject(fd *os.File) (mkdirObject, error) {
	st, err := fd.Stat()
	if err != nil {
		return mkdirObject{}, err
	}
	id, err := shareMountID(fd)
	if err != nil {
		return mkdirObject{}, err
	}
	s := st.Sys().(*syscall.Stat_t)
	return mkdirObject{Mount: id, Dev: uint64(s.Dev), Ino: s.Ino}, nil
}
func mkdirRootObject(root *os.Root) (mkdirObject, error) {
	fd, err := root.Open(".")
	if err != nil {
		return mkdirObject{}, err
	}
	defer fd.Close()
	return mkdirFileObject(fd)
}
func mkdirSyncDir(root *os.Root) error {
	fd, err := root.Open(".")
	if err != nil {
		return err
	}
	defer fd.Close()
	return fd.Sync()
}
func mkdirCanonicalRow(anchor string) []byte {
	b, _ := json.Marshal(searchQueueRow{Action: 0, Title: "Create directory", Source: anchor, Target: queuedMkdirLeaf, Exist: "--ignore-existing", Task: "Create directory"})
	return append(b, '\n')
}
func mkdirRowHash(b []byte) string { return disk.Hash(bytes.TrimSuffix(b, []byte{'\n'})) }

func mkdirPrivateChild(parent *os.Root, name string, create bool) (*os.Root, error) {
	if create {
		if err := parent.Mkdir(name, 0700); err != nil {
			return nil, err
		}
		if err := mkdirSyncDir(parent); err != nil {
			return nil, err
		}
	}
	st, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if st.Mode() != os.ModeDir|0700 || sharePermissionSnapshot(st).UID != os.Geteuid() {
		return nil, errTarget
	}
	root, err := pinNamedDirectory(parent, name, st)
	if err != nil {
		return nil, err
	}
	if err = sameShareMount(parent, root); err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}
func mkdirBucket(parent *os.Root, name string, create bool) (*os.Root, error) {
	r, err := mkdirPrivateChild(parent, name, false)
	if !create || !errors.Is(err, fs.ErrNotExist) {
		return r, err
	}
	r, err = mkdirPrivateChild(parent, name, true)
	if errors.Is(err, fs.ErrExist) {
		return mkdirPrivateChild(parent, name, false)
	}
	return r, err
}

// The supplied state directory is established by the agent configuration.
// All descendant file operations are relative to pinned, private directories.
func mkdirOpenJournal(state, run string, create bool) (*mkdirIntentJournal, error) {
	if !jobDigest.MatchString(run) || !filepath.IsAbs(state) || filepath.Clean(state) != state {
		return nil, errTarget
	}
	if err := trustedSearchDir(state); err != nil {
		return nil, err
	}
	named, err := os.Lstat(state)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(state)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	held, err := root.Stat(".")
	if err != nil || !os.SameFile(held, named) || held.Mode() != os.ModeDir|0700 || sharePermissionSnapshot(held).UID != os.Geteuid() {
		return nil, errTarget
	}
	bucket, err := mkdirBucket(root, "queue-mkdir-v1", create)
	if err != nil {
		return nil, err
	}
	defer bucket.Close()
	dir, err := mkdirPrivateChild(bucket, run, create)
	if err != nil {
		return nil, err
	}
	f, err := dir.Open(".")
	if err != nil {
		dir.Close()
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		dir.Close()
		return nil, err
	}
	j := &mkdirIntentJournal{dir: dir, lock: f, boot: mkdirBoot, mark: queuedMkdirMark, has: queuedMkdirHasMark}
	if !create {
		f, err := dir.OpenFile("intent", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			j.close()
			return nil, err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Sys().(*syscall.Stat_t).Nlink != 1 || sharePermissionSnapshot(st).UID != os.Geteuid() {
			j.close()
			return nil, errTarget
		}
		b, err := io.ReadAll(io.LimitReader(f, 32769))
		if err != nil || len(b) > 32768 || json.Unmarshal(b, &j.rec) != nil || j.rec.Run != run || !j.rec.valid() {
			j.close()
			return nil, errTarget
		}
	}
	return j, nil
}
func (m mkdirIntent) valid() bool {
	return m.validManagedCancel() && m.validManagedOrigin() && jobDigest.MatchString(m.Run) && mkdirUUID.MatchString(m.ID) && mkdirUUID.MatchString(m.Nonce) && mkdirUUID.MatchString(m.Boot) && safe(m.Share) && fileRelative(m.Relative) && jobDigest.MatchString(m.Version) && jobDigest.MatchString(m.Worker) && jobDigest.MatchString(m.Generation) && jobDigest.MatchString(m.Job) && jobDigest.MatchString(m.RowHash)
}
func (j *mkdirIntentJournal) close() {
	if j.lock != nil {
		j.lock.Close()
		j.lock = nil
	}
	if j.dir != nil {
		j.dir.Close()
		j.dir = nil
	}
}
func (j *mkdirIntentJournal) save() (err error) {
	if j.failed || j.lock == nil || !j.rec.valid() {
		return errTarget
	}
	defer func() {
		if err != nil {
			j.failed = true
		}
	}()
	b, err := json.Marshal(j.rec)
	if err != nil {
		return err
	}
	tmp := ".tmp-" + disk.ID()
	f, err := j.dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer j.dir.Remove(tmp)
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	e := f.Close()
	if err != nil {
		return err
	}
	if e != nil {
		return e
	}
	if err = j.dir.Rename(tmp, "intent"); err != nil {
		return err
	}
	return mkdirSyncDir(j.dir)
}
func (j *mkdirIntentJournal) check(ctx context.Context) error {
	if j == nil || j.failed || j.lock == nil {
		return errTarget
	}
	if j.rec.Purpose != "" {
		if j.rec.Purpose != managedMkdirPurpose {
			return errTarget
		}
		if j.rec.ConsumerRun == "" && (mkdirEarlyPhase(j.rec.Phase) || j.rec.Phase == "aborted") {
			return j.managedCheck(ctx, enqueueSearch)
		}
		return j.managedCheck(ctx, startSearch)
	}
	if err := authorize(ctx, startSearch, "host", "share:"+j.rec.Share); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := j.boot()
	if err != nil || b != j.rec.Boot {
		return errTarget
	}
	return nil
}
func beginDurableQueuedMkdir(ctx context.Context, stateDir, runID, queueGeneration, originalJob string, n NativeShares, share, relative, expectedTargetVersion string) (*durableQueuedMkdir, error) {
	return beginMkdirRuntime(ctx, stateDir, runID, queueGeneration, originalJob, n, share, relative, expectedTargetVersion, nativeQueuedMkdir())
}
func beginMkdirRuntime(ctx context.Context, state, run, generation, job string, n NativeShares, share, relative, expected string, r queuedMkdirRuntime) (*durableQueuedMkdir, error) {
	return beginQueueMkdirIntent(ctx, state, run, generation, job, n, share, relative, expected, r, "")
}

func beginQueueMkdirIntent(ctx context.Context, state, run, generation, job string, n NativeShares, share, relative, expected string, r queuedMkdirRuntime, purpose string) (*durableQueuedMkdir, error) {
	if !jobDigest.MatchString(run) || !jobDigest.MatchString(generation) {
		return nil, errTarget
	}
	switch purpose {
	case "":
		if !jobDigest.MatchString(job) {
			return nil, errTarget
		}
		if err := authorize(ctx, startSearch, "host", "share:"+share); err != nil {
			return nil, err
		}
	case managedMkdirPurpose:
		scope, _ := ctx.Value(managedMkdirContextKey{}).(managedMkdirCall)
		if !scope.matches(enqueueSearch, run, share, relative) || scope.req.Generation != generation || job != "" || !scope.req.authorized(ctx, enqueueSearch) {
			return nil, errTarget
		}
	default:
		return nil, errTarget
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b, err := mkdirBoot()
	if err != nil {
		return nil, err
	}
	w, err := r.worker()
	if err != nil {
		return nil, err
	}
	root, p, err := r.endpoints(n, share, relative)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	defer p.dir.Close()
	version, err := queuedMkdirFingerprint(share, relative, w, root, p)
	if err != nil || version != expected {
		return nil, errTarget
	}
	id := disk.ID()
	record := mkdirIntent{Run: run, ID: id, Nonce: disk.ID(), Boot: b, Share: share, Relative: relative, Version: version, Worker: w, Generation: generation, Job: job, Phase: "planned", RowHash: mkdirRowHash(mkdirCanonicalRow(filepath.Join(r.anchors, id, "work")))}
	if purpose == managedMkdirPurpose {
		record.Purpose = purpose
		record.OfferGeneration = generation
		record.Job = record.RowHash
	}
	record.Root, err = mkdirRootObject(root)
	if err != nil {
		return nil, err
	}
	record.Parent, err = mkdirRootObject(p.dir)
	if err != nil {
		return nil, err
	}
	j, err := mkdirOpenJournal(state, run, true)
	if err != nil {
		return nil, err
	}
	j.rec = record
	if err = j.save(); err != nil {
		j.close()
		return nil, err
	}
	tx, err := j.Prepare(ctx, n, r)
	if err != nil {
		j.close()
		return nil, err
	}
	return &durableQueuedMkdir{j: j, tx: tx, n: n, r: r}, nil
}

// Close never unmounts, unlinks or publishes. Recovery reopens the same intent.
func (d *durableQueuedMkdir) Close() {
	if d.pending != nil {
		d.pending.Close()
		d.pending = nil
	}
	if d.tx != nil {
		if d.tx.stage != nil {
			d.tx.stage.Close()
		}
		if d.tx.target.dir != nil {
			d.tx.target.dir.Close()
		}
		if d.tx.shareRoot != nil {
			d.tx.shareRoot.Close()
		}
		d.tx = nil
	}
	if d.j != nil {
		d.j.close()
	}
}
