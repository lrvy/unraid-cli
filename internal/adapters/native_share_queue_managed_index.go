package adapters

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const managedMkdirIndex = "queue-mkdir-managed-v1"
const managedMkdirRecordLimit = 32768

// Only a missing name under a verified private directory indicates an
// unmanaged job. Callers must propagate all other lookup errors.
var errNoManagedMkdir = errors.New("no managed mkdir index entry")

type managedMkdirLink struct {
	EnqueueRun string `json:"enqueue_run"`
	Job        string `json:"job"`
	Share      string `json:"share"`
	Relative   string `json:"relative"`
}

type managedMkdirRecord struct {
	Kind string           `json:"kind"`
	Key  string           `json:"key"`
	Link managedMkdirLink `json:"link"`
}

func managedMkdirKey(kind, key string) bool {
	return (kind == "job" || kind == "start" || kind == "cancel") && jobDigest.MatchString(key)
}

func (r managedMkdirRecord) valid() bool {
	l := r.Link
	if !managedMkdirKey(r.Kind, r.Key) || !jobDigest.MatchString(l.EnqueueRun) || !jobDigest.MatchString(l.Job) || !safe(l.Share) || !fileRelative(l.Relative) {
		return false
	}
	if r.Kind == "job" {
		return r.Key == l.Job
	}
	return r.Key != l.EnqueueRun
}

func managedMkdirIndexDir(state string, create bool) (*os.Root, error) {
	if !filepath.IsAbs(state) || filepath.Clean(state) != state {
		return nil, errTarget
	}
	named, err := os.Lstat(state)
	if err != nil {
		return nil, err
	}
	if named.Mode() != os.ModeDir|0700 || sharePermissionSnapshot(named).UID != os.Geteuid() {
		return nil, errTarget
	}
	root, err := os.OpenRoot(state)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	held, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	if !os.SameFile(named, held) || held.Mode() != os.ModeDir|0700 || sharePermissionSnapshot(held).UID != os.Geteuid() {
		return nil, errTarget
	}
	if !create {
		if _, err = root.Lstat(managedMkdirIndex); errors.Is(err, fs.ErrNotExist) {
			return nil, errNoManagedMkdir
		} else if err != nil {
			return nil, err
		}
		return mkdirPrivateChild(root, managedMkdirIndex, false)
	}
	dir, err := mkdirBucket(root, managedMkdirIndex, true)
	if err != nil {
		return nil, err
	}
	// A concurrent writer may have created the bucket but not yet synced its
	// parent. Sync even when reusing the existing directory.
	if err = mkdirSyncDir(root); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

func readManagedMkdirLink(dir *os.Root, kind, key string) (managedMkdirLink, error) {
	ep := fileEndpoint{dir, kind + "-" + key}
	if _, err := dir.Lstat(ep.name); errors.Is(err, fs.ErrNotExist) {
		return managedMkdirLink{}, errNoManagedMkdir
	} else if err != nil {
		return managedMkdirLink{}, err
	}
	fd, st, err := ep.open(false)
	if err != nil {
		return managedMkdirLink{}, err
	}
	defer fd.Close()
	if st.Mode() != 0600 || sharePermissionSnapshot(st).UID != os.Geteuid() || st.Sys().(*syscall.Stat_t).Nlink != 1 || st.Size() <= 0 || st.Size() > managedMkdirRecordLimit {
		return managedMkdirLink{}, errTarget
	}
	raw, err := io.ReadAll(io.LimitReader(fd, st.Size()+1))
	if err != nil {
		return managedMkdirLink{}, err
	}
	var rec managedMkdirRecord
	if int64(len(raw)) != st.Size() || json.Unmarshal(raw, &rec) != nil || rec.Kind != kind || rec.Key != key || !rec.valid() {
		return managedMkdirLink{}, errTarget
	}
	// Canonical bytes reject trailing data, duplicate keys and unknown fields.
	want, err := json.Marshal(rec)
	if err != nil || !bytes.Equal(raw, want) {
		return managedMkdirLink{}, errTarget
	}
	current, err := dir.Lstat(ep.name)
	if err != nil {
		return managedMkdirLink{}, err
	}
	if !os.SameFile(st, current) || fileGeneration(st) != fileGeneration(current) {
		return managedMkdirLink{}, errTarget
	}
	return rec.Link, nil
}

func lookupManagedMkdirLink(state, kind, key string) (managedMkdirLink, error) {
	if !managedMkdirKey(kind, key) {
		return managedMkdirLink{}, errTarget
	}
	dir, err := managedMkdirIndexDir(state, false)
	if err != nil {
		return managedMkdirLink{}, err
	}
	defer dir.Close()
	return readManagedMkdirLink(dir, kind, key)
}

func recordManagedMkdirLink(state, kind, key string, link managedMkdirLink) error {
	rec := managedMkdirRecord{kind, key, link}
	if !rec.valid() {
		return errTarget
	}
	raw, err := json.Marshal(rec)
	if err != nil || len(raw) > managedMkdirRecordLimit {
		return errTarget
	}
	dir, err := managedMkdirIndexDir(state, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	tmp := ".tmp-" + disk.ID()
	fd, err := dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	if err = fd.Chmod(0600); err == nil {
		_, err = fd.Write(raw)
	}
	if err == nil {
		err = fd.Sync()
	}
	closeErr := fd.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}

	dst := fileEndpoint{dir, kind + "-" + key}
	err = renameShareFile(fileEndpoint{dir, tmp}, dst, true)
	if errors.Is(err, fs.ErrExist) {
		// Sync below must include removal of our losing temporary entry.
		if err = dir.Remove(tmp); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	stored, err := readManagedMkdirLink(dir, kind, key)
	if errors.Is(err, errNoManagedMkdir) {
		// A published or competing record vanished before readback.
		return errTarget
	}
	if err != nil {
		return err
	}
	if stored != link {
		return fs.ErrExist
	}
	return mkdirSyncDir(dir)
}
