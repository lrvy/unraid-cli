package artifacts

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// Limits apply to archive payloads, retained disk usage, ZIP metadata and
// inflated validation work independently. No archive is held in memory.
const (
	flashFileLimit     int64  = 16 << 30
	flashStoreLimit    int64  = 32 << 30
	flashInflatedLimit uint64 = 32 << 30
)

var ErrFlashLimit = errors.New("flash archive exceeds available storage or size limit")
var ErrFlashBusy = errors.New("another flash archive is being published")
var errFlashZIP = errors.New("invalid or incomplete boot archive")
var flashID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

type FlashArchive struct {
	Meta
	SourceAction string `json:"source_action"`
	RunID        string `json:"run_id,omitempty"`
	Size         int64  `json:"size_bytes"`
	SHA256       string `json:"sha256"`
}

func (s Store) flashDirectory() (string, error) {
	abs, e := filepath.Abs(s.Dir)
	if e != nil {
		return "", e
	}
	root, e := filepath.EvalSymlinks(abs)
	if e != nil {
		return "", e
	}
	if root == "/boot" || strings.HasPrefix(root, "/boot/") {
		return "", errors.New("archive state must reside outside boot device")
	}
	if boot, e := os.Stat("/boot"); e == nil {
		st, e := os.Stat(root)
		base, bErr := os.Stat("/")
		if e != nil || bErr != nil {
			return "", errors.New("cannot verify archive destination")
		}
		dev := func(f os.FileInfo) uint64 { return uint64(f.Sys().(*syscall.Stat_t).Dev) }
		if dev(boot) != dev(base) && dev(boot) == dev(st) {
			return "", errors.New("archive state is on boot device")
		}
	}
	dir := filepath.Join(root, "flash-archives")
	if st, e := os.Lstat(dir); e == nil && (!st.IsDir() || st.Mode().Perm()&0077 != 0) {
		return "", errors.New("private archive directory unavailable")
	}
	return dir, nil
}
func (s Store) FlashDestination() error { _, e := s.flashDirectory(); return e }

func (s Store) GetFlash(id string) (FlashArchive, error) {
	var m FlashArchive
	if !flashID.MatchString(id) {
		return m, os.ErrNotExist
	}
	dir, e := s.flashDirectory()
	if e != nil {
		return m, e
	}
	if e = disk.Load(filepath.Join(dir, id+".json"), &m); e != nil {
		return FlashArchive{}, e
	}
	if m.ID != id || m.Action != "storage.flash.backup.download" || m.Target != "host" || m.Owner == "" || m.Size <= 0 || m.Size > flashFileLimit || len(m.SHA256) != 64 {
		return FlashArchive{}, errFlashZIP
	}
	return m, nil
}
func (s Store) OpenFlash(m FlashArchive) (*os.File, error) {
	dir, e := s.flashDirectory()
	if e != nil {
		return nil, e
	}
	if !flashID.MatchString(m.ID) {
		return nil, os.ErrNotExist
	}
	f, e := os.OpenFile(filepath.Join(dir, m.ID+".zip"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return nil, e
	}
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() || st.Size() != m.Size {
		f.Close()
		return nil, errFlashZIP
	}
	return f, nil
}
func (s Store) RemoveExpiredFlash(id string, now time.Time) {
	m, e := s.GetFlash(id)
	if e != nil || now.Before(m.Expires) {
		return
	}
	dir, e := s.flashDirectory()
	if e != nil {
		return
	}
	os.Remove(filepath.Join(dir, id+".json"))
	os.Remove(filepath.Join(dir, id+".zip"))
}

// Cleanup is performed under a writer lease, including after a crashed stream.
func (s Store) sweepFlash(dir string, now time.Time) (int64, error) {
	entries, e := os.ReadDir(dir)
	if e != nil {
		return 0, e
	}
	var size int64
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".pending-") {
			if e := os.Remove(filepath.Join(dir, name)); e != nil {
				return 0, e
			}
			continue
		}
		id, ok := strings.CutSuffix(name, ".zip")
		if !ok || !flashID.MatchString(id) {
			continue
		}
		m, e := s.GetFlash(id)
		if errors.Is(e, os.ErrNotExist) {
			if e = os.Remove(filepath.Join(dir, name)); e != nil && !errors.Is(e, os.ErrNotExist) {
				return 0, e
			}
			continue
		}
		if e != nil {
			return 0, e
		}
		if !now.Before(m.Expires) {
			s.RemoveExpiredFlash(id, now)
			continue
		}
		size += m.Size
	}
	return size, nil
}
func leaseFlash(dir string) (*os.File, error) {
	f, e := os.OpenFile(filepath.Join(dir, "writer.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, e
	}
	e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if e != nil {
		f.Close()
		if errors.Is(e, syscall.EWOULDBLOCK) {
			return nil, ErrFlashBusy
		}
		return nil, e
	}
	return f, nil
}

// Restore expiry timers after an agent restart. An active writer owns cleanup.
func (s Store) RestoreFlash(now func() time.Time) {
	dir, e := s.flashDirectory()
	if e != nil {
		return
	}
	lease, e := leaseFlash(dir)
	if e != nil {
		return
	}
	defer lease.Close()
	if _, e = s.sweepFlash(dir, now()); e != nil {
		return
	}
	entries, e := os.ReadDir(dir)
	if e != nil {
		return
	}
	for _, f := range entries {
		if id, ok := strings.CutSuffix(f.Name(), ".json"); ok {
			if m, e := s.GetFlash(id); e == nil {
				s.armFlashExpiry(m, now)
			}
		}
	}
}
func (s Store) armFlashExpiry(m FlashArchive, now func() time.Time) {
	time.AfterFunc(m.Expires.Sub(now()), func() { s.RemoveExpiredFlash(m.ID, now()) })
}

type flashWriter struct {
	w      io.Writer
	left   int64
	cancel context.CancelFunc
	ctx    context.Context
}

func (w *flashWriter) Write(b []byte) (int, error) {
	if e := w.ctx.Err(); e != nil {
		return 0, e
	}
	if int64(len(b)) > w.left {
		w.cancel()
		return 0, ErrFlashLimit
	}
	n, e := w.w.Write(b)
	w.left -= int64(n)
	if e != nil {
		w.cancel()
	}
	return n, e
}
func (s Store) PublishFlash(ctx context.Context, m FlashArchive, now func() time.Time, ttl time.Duration, produce func(context.Context, io.Writer) error) (FlashArchive, error) {
	if !flashID.MatchString(m.ID) || m.Owner == "" || m.Target != "host" || m.Action != "storage.flash.backup.download" || ttl <= 0 {
		return FlashArchive{}, errFlashZIP
	}
	dir, e := s.flashDirectory()
	if e != nil {
		return FlashArchive{}, e
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return FlashArchive{}, e
	}
	lease, e := leaseFlash(dir)
	if e != nil {
		return FlashArchive{}, e
	}
	defer lease.Close()
	used, e := s.sweepFlash(dir, now())
	if e != nil {
		return FlashArchive{}, e
	}
	var stat syscall.Statfs_t
	if e = syscall.Statfs(dir, &stat); e != nil {
		return FlashArchive{}, e
	}
	free := int64(stat.Bavail) * int64(stat.Bsize)
	limit := min(flashFileLimit, flashStoreLimit-used, free-(64<<20))
	if limit <= 0 {
		return FlashArchive{}, ErrFlashLimit
	}
	f, e := os.CreateTemp(dir, ".pending-")
	if e != nil {
		return FlashArchive{}, e
	}
	// Deferred calls run LIFO: register the unlink first so the descriptor is
	// closed before the name is removed. An unlink of an open file leaves a
	// .fuse_hidden* on shfs, hiding the pending archive from the store sweep.
	// os.Remove is a no-op once the file has been renamed to its final name.
	defer func() {
		os.Remove(f.Name())
		f.Close()
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	digest := sha256.New()
	w := &flashWriter{io.MultiWriter(f, digest), limit, cancel, ctx}
	if e = produce(ctx, w); e != nil {
		return FlashArchive{}, e
	}
	m.Size = limit - w.left
	if e = validateFlashZIP(ctx, f, m.Size); e != nil {
		return FlashArchive{}, e
	}
	m.SHA256 = hex.EncodeToString(digest.Sum(nil))
	m.Expires = now().Add(ttl)
	if e = f.Sync(); e != nil {
		return FlashArchive{}, e
	}
	if e = f.Close(); e != nil {
		return FlashArchive{}, e
	}
	dest := filepath.Join(dir, m.ID+".zip")
	if _, e = os.Lstat(dest); !errors.Is(e, os.ErrNotExist) {
		return FlashArchive{}, errors.New("archive reference collision")
	}
	if e = os.Rename(f.Name(), dest); e != nil {
		return FlashArchive{}, e
	}
	if e = disk.Save(filepath.Join(dir, m.ID+".json"), m); e != nil {
		os.Remove(filepath.Join(dir, m.ID+".json"))
		os.Remove(dest)
		return FlashArchive{}, e
	}
	s.armFlashExpiry(m, now)
	return m, nil
}

// Bound central directory allocations before archive/zip parses entries. ZIP64
// is used by streamable zip writers and by archives over 4 GiB.
func boundedZIPDirectory(r io.ReaderAt, size int64) bool {
	if size < 22 {
		return false
	}
	tail := make([]byte, min(size, 65557))
	if _, e := r.ReadAt(tail, size-int64(len(tail))); e != nil {
		return false
	}
	pos := bytes.LastIndex(tail, []byte("PK\x05\x06"))
	if pos < 0 || len(tail)-pos < 22 {
		return false
	}
	x := tail[pos:]
	u := binary.LittleEndian
	if int(u.Uint16(x[20:22]))+22 != len(x) || u.Uint32(x[4:8]) != 0 {
		return false
	}
	count := uint64(u.Uint16(x[10:12]))
	length := uint64(u.Uint32(x[12:16]))
	start := uint64(u.Uint32(x[16:20]))
	end := size - int64(len(tail)) + int64(pos)
	var locator [20]byte
	if end >= 20 {
		_, _ = r.ReadAt(locator[:], end-20)
	}
	if string(locator[:4]) == "PK\x06\x07" {
		zoff := u.Uint64(locator[8:16])
		if zoff > uint64(size-22) || u.Uint32(locator[4:8]) != 0 || u.Uint32(locator[16:20]) != 1 {
			return false
		}
		var z [56]byte
		if _, e := r.ReadAt(z[:], int64(zoff)); e != nil || string(z[:4]) != "PK\x06\x06" || u.Uint64(z[16:24]) != 0 {
			return false
		}
		end = int64(zoff)
		count = u.Uint64(z[32:40])
		length = u.Uint64(z[40:48])
		start = u.Uint64(z[48:56])
	}
	if count < 2 || count > 32768 || length == 0 || length > 16<<20 || start > uint64(end) || uint64(end)-start != length {
		return false
	}
	// archive/zip reads records until the directory actually ends. Counting
	// raw headers prevents forged EOCD lengths or counts from bypassing limits.
	cursor := int64(start)
	var header [46]byte
	for range count {
		if cursor > end-46 {
			return false
		}
		if _, e := r.ReadAt(header[:], cursor); e != nil || string(header[:4]) != "PK\x01\x02" {
			return false
		}
		cursor += 46 + int64(u.Uint16(header[28:30])) + int64(u.Uint16(header[30:32])) + int64(u.Uint16(header[32:34]))
	}
	return cursor == end
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	return r.r.Read(b)
}
func validateFlashZIP(ctx context.Context, f *os.File, size int64) error {
	if !boundedZIPDirectory(f, size) {
		return errFlashZIP
	}
	z, e := zip.NewReader(f, size)
	if e != nil {
		return errFlashZIP
	}
	var total uint64
	kernel, config := false, false
	for _, entry := range z.File {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := strings.TrimSuffix(entry.Name, "/")
		if !fs.ValidPath(name) || strings.Contains(name, "\\") || entry.UncompressedSize64 > flashInflatedLimit-total {
			return errFlashZIP
		}
		total += entry.UncompressedSize64
		if name == "bzimage" && entry.UncompressedSize64 > 0 {
			kernel = true
		}
		if strings.HasPrefix(name, "config/") && !entry.FileInfo().IsDir() {
			config = true
		}
		r, e := entry.Open()
		if e != nil {
			return errFlashZIP
		}
		_, e = io.Copy(io.Discard, contextReader{ctx, r})
		ce := r.Close()
		if e != nil || ce != nil {
			return errFlashZIP
		}
	}
	if !kernel || !config {
		return errFlashZIP
	}
	return nil
}
