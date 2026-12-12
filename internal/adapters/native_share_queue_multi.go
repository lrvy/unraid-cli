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
	"syscall"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// The stock UI consumes one head at a time. Keep every sibling in the
// original jobs inode, so an interruption never strands the other jobs.
func dispatchHead(q ShareQueue, raw []byte, r ShareQueueDispatch) (queueUndoSpan, error) {
	span, err := q.undoSpan(raw, ShareQueueChange{r.Generation, r.Job})
	if err != nil || span.position != 1 {
		return queueUndoSpan{}, errTarget
	}
	return span, nil
}

type searchHeadJournal struct {
	Device, Inode uint64
	Start         int
	Record        []byte
	Next          string
	SuffixSize    int
	SuffixHash    string
}

func writeQueueSpan(f *os.File, span queueUndoSpan, data []byte) error {
	if len(data) != span.end-span.start || !span.insidePage() {
		return errTarget
	}
	if err := canMaskQueueRow(f, span); err != nil {
		return err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	n, err := writer.Write(data)
	writer.Close()
	if err != nil || n != len(data) {
		return errors.Join(io.ErrShortWrite, err)
	}
	return maskQueueRow(f, reader, span)
}

// Record the original bytes before masking the head. Moving prepared to
// active is the commit point. Recovery restores an unpublished head, and
// never submits a command a second time.
func (s shareSearchSpool) publishMulti(ctx context.Context, f *os.File, lease shareQueueLease, job string, q ShareQueue, raw []byte, span queueUndoSpan) error {
	path := filepath.Join(s.dir, queueFileName)
	meta := filepath.Join(job, "head-journal")
	if err := canMaskQueueRow(f, span); err != nil {
		return errors.Join(ErrNotApplied, err)
	}
	if _, err := os.Lstat(meta); !errors.Is(err, fs.ErrNotExist) {
		return ErrNotApplied
	}
	st, err := f.Stat()
	if err != nil {
		return errors.Join(ErrNotApplied, err)
	}
	stamp := st.Sys().(*syscall.Stat_t)
	original := raw[span.start:span.end]
	suffix := raw[span.end:]
	j := searchHeadJournal{
		Device: uint64(stamp.Dev), Inode: uint64(stamp.Ino), Start: span.start, Record: original,
		Next: q.Items[1].ID, SuffixSize: len(suffix), SuffixHash: disk.Hash(suffix),
	}
	body, err := json.Marshal(j)
	if err != nil {
		return errors.Join(ErrNotApplied, err)
	}
	if err = disk.Write(meta, body); err != nil {
		return errors.Join(ErrNotApplied, err)
	}
	masked := bytes.Repeat([]byte(" "), len(original))
	changed := false
	err = lease.commit(func() error {
		now, _, e := queueSnapshot(f, path)
		if e != nil || now.Generation != q.Generation || ctx.Err() != nil || s.idle() != nil {
			return ErrNotApplied
		}
		if e = writeQueueSpan(f, span, masked); e != nil {
			return e
		}
		changed = true
		_, observed, e := queueSnapshot(f, path)
		if e != nil || len(observed) != len(raw) || !bytes.Equal(observed[:span.start], raw[:span.start]) || !bytes.Equal(observed[span.start:span.end], masked) || !bytes.Equal(observed[span.end:], suffix) {
			// The pathname or its contents changed independently. Retain the
			// identity and bytes for recovery without touching that state.
			return errors.Join(errTarget, e)
		}
		if e = s.idle(); e != nil {
			return e
		}
		if e = ctx.Err(); e == nil {
			e = queueRelocate(filepath.Join(job, "prepared"), filepath.Join(s.dir, "file.manager.active"))
			if e == nil {
				return nil
			}
			// A stock UI dispatch raced this one. Keep the inactive intent
			// until that worker has exited and the complete suffix matches.
			if errors.Is(e, fs.ErrExist) || s.idle() != nil {
				return e
			}
		}
		if restore := writeQueueSpan(f, span, original); restore != nil {
			return errors.Join(e, restore)
		}
		changed = false
		return errors.Join(ErrNotApplied, errTarget, e)
	})
	if err != nil && changed {
		// Leave both prepared and the journal for recovery under a new lease.
		return err
	}
	if err != nil && !errors.Is(err, ErrNotApplied) {
		// An unexpected kernel write error must be inspected before cleanup.
		return err
	}
	if e := os.Remove(meta); e != nil {
		return errors.Join(err, e)
	}
	if err != nil {
		_ = os.Remove(filepath.Join(job, "prepared"))
	}
	return err
}

func (s shareSearchSpool) recoverMulti(job string) error {
	meta := filepath.Join(job, "head-journal")
	data, err := searchSafeRead(meta, 2*int64(os.Getpagesize())+1024)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	prepared := filepath.Join(job, "prepared")
	if _, err = os.Lstat(prepared); errors.Is(err, fs.ErrNotExist) {
		return os.Remove(meta) // already published
	} else if err != nil {
		return err
	}
	var j searchHeadJournal
	if json.Unmarshal(data, &j) != nil || !jobDigest.MatchString(j.Next) || len(j.Record) == 0 || len(j.Record) > os.Getpagesize() || j.Start < 0 || j.Start > queueReadLimit || j.SuffixSize < 1 || j.SuffixSize > queueReadLimit || !jobDigest.MatchString(j.SuffixHash) {
		return errTarget
	}
	span := queueUndoSpan{position: 1, start: j.Start, end: j.Start + len(j.Record)}
	path := filepath.Join(s.dir, queueFileName)
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	lease, err := s.lease(f)
	if err != nil {
		return err
	}
	defer lease.close()
	e := lease.commit(func() error {
		q, raw, e := queueSnapshot(f, path)
		if e != nil {
			return e
		}
		st, e := f.Stat()
		if e != nil {
			return e
		}
		id := st.Sys().(*syscall.Stat_t)
		if uint64(id.Dev) != j.Device || uint64(id.Ino) != j.Inode || span.end > len(raw) || len(bytes.Trim(raw[:span.start], " ")) != 0 {
			return errTarget
		}
		// An append beyond the saved suffix can coexist with a recovered
		// head. A changed or removed sibling makes the old order ambiguous.
		if len(raw)-span.end < j.SuffixSize || disk.Hash(raw[span.end:span.end+j.SuffixSize]) != j.SuffixHash {
			return errTarget
		}
		window := raw[span.start:span.end]
		if bytes.Equal(window, j.Record) {
			return nil
		}
		if s.idle() != nil || len(bytes.Trim(window, " ")) != 0 || len(q.Items) == 0 || q.Items[0].ID != j.Next {
			return errTarget
		}
		return writeQueueSpan(f, span, j.Record)
	})
	if e != nil {
		return e
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = os.Remove(meta); err != nil {
		return err
	}
	return os.Remove(prepared)
}
