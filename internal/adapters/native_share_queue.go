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
	"strconv"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const undoShareQueue = "shares.jobs.undo"
const queueFileName = "file.manager.jobs"
const queueReadLimit = 1 << 20

type ShareQueue struct {
	Generation string           `json:"generation"`
	Items      []ShareQueuedJob `json:"items"`
}
type ShareQueuedJob struct {
	ID        string `json:"id"`
	Operation string `json:"operation"`
}
type ShareQueueChange struct{ Generation, Job string }

// The WebGUI assigns one-based positions at display time, not durable job
// identifiers. Only expose digests of complete native records.
func parseShareQueue(raw []byte, revision string) (ShareQueue, error) {
	if len(raw) > queueReadLimit {
		return ShareQueue{}, errTarget
	}
	result := ShareQueue{Items: []ShareQueuedJob{}, Generation: storageDigest([]string{revision, disk.Hash(raw)})}
	if len(raw) == 0 {
		return result, nil
	}
	lines, ok := bytes.CutSuffix(raw, []byte("\n"))
	if !ok {
		return ShareQueue{}, errors.New("incomplete native file queue")
	}
	for line := range bytes.SplitSeq(lines, []byte("\n")) {
		var item struct {
			Action *int
			Source string
		}
		if err := json.Unmarshal(line, &item); err != nil || item.Action == nil || item.Source == "" {
			return ShareQueue{}, errors.New("invalid native file queue record")
		}
		op := fileManagerOps[*item.Action]
		if op == "" {
			op = "other"
		}
		result.Items = append(result.Items, ShareQueuedJob{disk.Hash(bytes.TrimLeft(line, " ")), op})
	}
	return result, nil
}

// WebGUI uses physical line numbers for undo and counts valid JSON rows for
// display. A removed middle row (including its newline) becomes leading JSON
// whitespace on its successor, so both views retain identical positions.
type queueUndoSpan struct {
	position, start, end int
	tail                 bool
}

func (q ShareQueue) undoSpan(raw []byte, r ShareQueueChange) (queueUndoSpan, error) {
	var selected queueUndoSpan
	if !jobDigest.MatchString(r.Generation) || !jobDigest.MatchString(r.Job) || q.Generation != r.Generation {
		return selected, errTarget
	}
	start := 0
	for i, item := range q.Items {
		end := start + bytes.IndexByte(raw[start:], '\n') + 1
		if end <= start {
			return queueUndoSpan{}, errTarget
		}
		if item.ID == r.Job {
			if selected.position != 0 {
				return queueUndoSpan{}, errors.New("queued job is ambiguous")
			}
			selected = queueUndoSpan{i + 1, start, end, end == len(raw)}
			if !selected.tail {
				// Repeated removals may leave many pages of existing spaces.
				// Only the current JSON bytes and newline require a write.
				for raw[selected.start] == ' ' {
					selected.start++
				}
			}
		}
		start = end
	}
	if selected.position == 0 {
		return queueUndoSpan{}, errTarget
	}
	return selected, nil
}

func (s queueUndoSpan) result(raw []byte) []byte {
	if s.tail {
		return raw[:s.start]
	}
	for i := s.start; i < s.end; i++ {
		raw[i] = ' '
	}
	return raw
}

func (s queueUndoSpan) insidePage() bool {
	return s.start >= 0 && s.end > s.start && s.start/os.Getpagesize() == (s.end-1)/os.Getpagesize()
}

func queueSnapshot(f *os.File, path string) (ShareQueue, []byte, error) {
	before, err := f.Stat()
	if err != nil {
		return ShareQueue{}, nil, err
	}
	n := before.Sys().(*syscall.Stat_t)
	if !before.Mode().IsRegular() || before.Mode().Perm()&0022 != 0 || n.Nlink != 1 || n.Uid != uint32(os.Geteuid()) || before.Size() > queueReadLimit {
		return ShareQueue{}, nil, errTarget
	}
	raw, err := io.ReadAll(io.NewSectionReader(f, 0, queueReadLimit+1))
	if err != nil {
		return ShareQueue{}, nil, err
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, current) || fileGeneration(before) != fileGeneration(current) || int64(len(raw)) != before.Size() {
		return ShareQueue{}, nil, errTarget
	}
	q, err := parseShareQueue(raw, fileGeneration(current))
	return q, raw, err
}

func readShareQueue(ctx context.Context, path string) (ShareQueue, error) {
	if err := ctx.Err(); err != nil {
		return ShareQueue{}, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return parseShareQueue(nil, "absent")
	}
	if err != nil {
		return ShareQueue{}, err
	}
	defer f.Close()
	q, _, err := queueSnapshot(f, path)
	return q, err
}

func (NativeShares) Queue(ctx context.Context) (ShareQueue, error) {
	return readShareQueue(ctx, filepath.Join("/var/tmp", queueFileName))
}

func (n NativeShares) QueueVersion(ctx context.Context, action string, r ShareQueueChange) (string, error) {
	if action != undoShareQueue {
		return "", errTarget
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path := filepath.Join("/var/tmp", queueFileName)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	q, raw, err := queueSnapshot(f, path)
	if err != nil {
		return "", err
	}
	span, err := q.undoSpan(raw, r)
	if err != nil {
		return "", err
	}
	if err = checkOrdinaryQueueUndo(raw[span.start:span.end]); err != nil {
		return "", err
	}
	if !span.tail {
		if err = canMaskQueueRow(f, span); err != nil {
			return "", err
		}
	}
	return q.Generation, nil
}

type shareQueueLease interface {
	commit(func() error) error
	close()
}

func (NativeShares) ChangeQueue(ctx context.Context, action string, r ShareQueueChange) (Reference, error) {
	return changeNativeQueue(ctx, filepath.Join("/var/tmp", queueFileName), action, r, acquireShareQueueLease)
}

func changeNativeQueue(ctx context.Context, path, action string, r ShareQueueChange, acquire func(*os.File) (shareQueueLease, error)) (Reference, error) {
	if action != undoShareQueue || authorize(ctx, action, "host") != nil || ctx.Err() != nil {
		return Reference{}, ErrNotApplied
	}
	// Keep the native inode so that blocked opens and appenders see the edit.
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm()&0022 != 0 || before.Sys().(*syscall.Stat_t).Nlink != 1 || before.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return Reference{}, ErrNotApplied
	}
	lease, err := acquire(f)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer lease.close()
	q, raw, err := queueSnapshot(f, path)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	span, err := q.undoSpan(raw, r)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if err = checkOrdinaryQueueUndo(raw[span.start:span.end]); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	apply := func() error { return f.Truncate(int64(span.start)) }
	if !span.tail {
		if err = canMaskQueueRow(f, span); err != nil {
			return Reference{}, errors.Join(ErrNotApplied, err)
		}
		pipe, w, e := os.Pipe()
		if e != nil {
			return Reference{}, errors.Join(ErrNotApplied, e)
		}
		defer pipe.Close()
		size := span.end - span.start
		n, e := w.Write(bytes.Repeat([]byte(" "), size))
		w.Close()
		if e != nil || n != size {
			return Reference{}, errors.Join(ErrNotApplied, e, io.ErrShortWrite)
		}
		apply = func() error { return maskQueueRow(f, pipe, span) }
	}
	err = lease.commit(func() error {
		now, e := os.Lstat(path)
		if e != nil || !os.SameFile(before, now) || fileGeneration(before) != fileGeneration(now) || ctx.Err() != nil {
			return ErrNotApplied
		}
		return apply()
	})
	if err != nil {
		return Reference{}, err
	}
	if err = f.Sync(); err != nil {
		return Reference{}, err
	}
	after, observed, err := queueSnapshot(f, path)
	if err != nil || !bytes.Equal(observed, span.result(raw)) {
		return Reference{}, errors.New("native queue changed before undo readback")
	}
	return queueUndoReference(r.Job, after.Generation, span.position), nil
}

func queueUndoReference(job, generation string, position int) Reference {
	return Reference{Ref: job, Values: map[string]string{"state": "removed", "job": job, "generation": generation, "position": strconv.Itoa(position)}}
}

func (f FakeShares) Queue(ctx context.Context) (ShareQueue, error) {
	defer f.locked("shares.jobs.queue.get")()
	return f.fakeQueue(ctx)
}
func (f FakeShares) fakeQueue(ctx context.Context) (ShareQueue, error) {
	if err := ctx.Err(); err != nil {
		return ShareQueue{}, err
	}
	return parseShareQueue([]byte(f.Tasks[queueFileName]), f.Tasks["file.manager.queue.generation"])
}
func (f FakeShares) plainUndoSpan(q ShareQueue, raw []byte, r ShareQueueChange) (queueUndoSpan, error) {
	span, err := q.undoSpan(raw, r)
	if err != nil || (!span.tail && !span.insidePage()) {
		return queueUndoSpan{}, errTarget
	}
	if q.Items[span.position-1].Operation == "mkdir" {
		var row struct{ Source string }
		if err := json.Unmarshal(raw[span.start:span.end], &row); err != nil || strings.HasPrefix(row.Source, fakePrivateQueueRoot) {
			return queueUndoSpan{}, errTarget
		}
	}
	return span, nil
}
func (f FakeShares) QueueVersion(ctx context.Context, action string, r ShareQueueChange) (string, error) {
	defer f.locked("version")()
	if action != undoShareQueue {
		return "", errTarget
	}
	q, err := f.fakeQueue(ctx)
	if err != nil {
		return "", err
	}
	_, err = f.plainUndoSpan(q, []byte(f.Tasks[queueFileName]), r)
	if err != nil {
		return "", err
	}
	return q.Generation, nil
}
func (f FakeShares) ChangeQueue(ctx context.Context, action string, r ShareQueueChange) (Reference, error) {
	if action != undoShareQueue || authorize(ctx, action, "host") != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.locked(action)()
	q, err := f.fakeQueue(ctx)
	if err != nil || f.Fail["host"] {
		return Reference{}, ErrNotApplied
	}
	raw := []byte(f.Tasks[queueFileName])
	span, err := f.plainUndoSpan(q, raw, r)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	f.Tasks[queueFileName] = string(span.result(raw))
	delete(f.Tasks, fakeQueueBinding+r.Job)
	f.Tasks["file.manager.queue.generation"] = disk.ID()
	after, err := f.fakeQueue(ctx)
	if err != nil {
		return Reference{}, err
	}
	return queueUndoReference(r.Job, after.Generation, span.position), nil
}
