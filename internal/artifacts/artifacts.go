package artifacts

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

type Meta struct {
	ID       string    `json:"id"`
	Owner    string    `json:"owner"`
	Filename string    `json:"filename"`
	Action   string    `json:"action"`
	Target   string    `json:"target"`
	Expires  time.Time `json:"expires"`
}

const (
	subjectByteLimit = 64 << 20
	totalByteLimit   = 256 << 20
)

var ErrLimit = errors.New("artifact storage limit reached")

type Store struct {
	Dir string
	// Ordinary payload and metadata bytes; zero selects the defaults above.
	SubjectBytes, TotalBytes int64
}

func (s Store) directory() string { return filepath.Join(s.Dir, "artifacts") }
func (s Store) path(id string) string {
	return filepath.Join(s.directory(), disk.Hash([]byte(id)))
}

// Lock the directory inode, not a published object. A sweep (including by a
// restarting agent) must never see the gap between writing bytes and metadata.
func (s Store) lock(mode int) (*os.File, error) {
	dir := s.directory()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), mode)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (s Store) Put(m Meta, b []byte) error { return s.PutReader(m, bytes.NewReader(b), time.Now()) }

// PutReader admits and publishes under the same lease so concurrent transfers
// can't spend the same remaining quota. The metadata is the publication marker.
func (s Store) PutReader(m Meta, r io.Reader, now time.Time) (err error) {
	lock, err := s.lock(syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer lock.Close()
	used, err := s.sweepLocked(now, m.Owner)
	if err != nil {
		return err
	}
	meta, err := json.MarshalIndent(m, "", "  ") // same on-disk format as disk.Save
	if err != nil {
		return err
	}
	subject, total := s.SubjectBytes, s.TotalBytes
	if subject == 0 {
		subject = subjectByteLimit
	}
	if total == 0 {
		total = totalByteLimit
	}
	left := min(subject-used.subject, total-used.total) - int64(len(meta))
	if left < 0 {
		return ErrLimit
	}
	path := s.path(m.ID)
	f, err := os.OpenFile(path+".bin", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			f.Close()
			err = errors.Join(err, removeIfPresent(path+".bin"))
		}
	}()
	// Probe one byte beyond the allowance without writing that byte to disk.
	n, err := io.Copy(f, io.LimitReader(r, left))
	if err != nil {
		return err
	}
	if n == left {
		if extra, err := io.CopyN(io.Discard, r, 1); extra != 0 {
			return ErrLimit
		} else if err != io.EOF {
			return err
		}
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := disk.Write(path+".json", meta); err != nil {
		// A directory sync error can occur after the metadata rename.
		if st, statErr := os.Lstat(path + ".json"); statErr == nil && st.Mode().IsRegular() {
			err = errors.Join(err, removeIfPresent(path+".json"))
		}
		return err
	}
	published = true
	return nil
}

func (s Store) Get(id string) (m Meta, e error) { e = disk.Load(s.path(id)+".json", &m); return }
func (s Store) BytesPath(id string) string      { return s.path(id) + ".bin" }
