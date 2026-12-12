package adapters

import (
	"bytes"
	"context"
	"slices"
	"strings"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const fakeQueueBinding = "file.manager.dispatch.binding."
const fakeQueueActive = "file.manager.dispatch.active"
const fakePrivateQueueRoot = "/synthetic/queue/"

// Bind the fake's opaque queue record to the same source and search that
// were authorized during enqueue. For a stock WebGUI row, the same strict
// search and source checks as the native adapter apply.
func (f FakeShares) fakeSearchBinding(r ShareQueueDispatch) string {
	key := "host"
	if r.Share != "" {
		key = "share:" + r.Share
	}
	return storageDigest([]string{r.Share, r.Source, r.Operation, r.Pattern, f.Versions[key]})
}

func (f FakeShares) inspectQueueDispatch(ctx context.Context, action, key string, r ShareQueueDispatch) (string, error) {
	keys, err := r.keys()
	if err != nil || !slices.Contains(keys, key) || f.Versions[key] == "" {
		return "", errTarget
	}
	q, err := f.fakeQueue(ctx)
	if err != nil {
		return "", err
	}
	if q.Generation != r.Generation {
		return "", errTarget
	}
	if r.Share != "" {
		if _, ok := f.Configs[r.Share]; !ok {
			return "", errTarget
		}
		if _, ok := f.Directories[r.Share+"/."]; !ok {
			return "", errTarget
		}
	}
	if r.Operation == "mkdir" {
		if f.Tasks["file.manager.active"] != "" || f.Tasks["file.manager.pid"] != "" {
			return "", errTarget
		}
		destination, err := f.directoryVersion(r.Share, r.Path)
		if err != nil {
			return "", err
		}
		switch action {
		case enqueueSearch:
			if r.Job != "" || len(q.Items) != 0 {
				return "", errTarget
			}
		case undoShareQueue:
			if f.Tasks[fakeQueueBinding+r.Job] != destination {
				return "", errTarget
			}
			if _, err = fakeMkdirUndoSpan(q, []byte(f.Tasks[queueFileName]), r); err != nil {
				return "", err
			}
		case startSearch:
			if len(q.Items) != 1 || q.Items[0].ID != r.Job || q.Items[0].Operation != "mkdir" {
				return "", errTarget
			}
			binding, managed := f.Tasks[fakeQueueBinding+r.Job]
			if managed {
				if binding != destination {
					return "", errTarget
				}
			} else if !r.nativeMkdir([]byte(f.Tasks[queueFileName]), r.sourcePath("/mnt", "/boot/config")) {
				return "", errTarget
			}
		default:
			return "", errTarget
		}
		return r.version(action, destination, ""), nil
	}
	worker := ""
	switch action {
	case enqueueSearch:
		if r.Job != "" {
			return "", errTarget
		}
	case startSearch:
		if f.Fail["file.manager.worker"] {
			return "", errTarget
		}
		worker = "native-fixture:" + f.Tasks["file.manager.worker"]
		if len(q.Items) == 0 || r.Job != q.Items[0].ID || slices.ContainsFunc(q.Items[1:], func(job ShareQueuedJob) bool { return job.ID == r.Job }) {
			return "", errTarget
		}
		head, _, _ := strings.Cut(f.Tasks[queueFileName], "\n")
		bound := f.Tasks[fakeQueueBinding+r.Job] == f.fakeSearchBinding(r)
		stock := r.nativeSearch([]byte(head), r.sourcePath("/mnt", "/boot/config"))
		if (!bound && !stock) || f.Tasks["file.manager.active"] != "" || f.Tasks["file.manager.pid"] != "" {
			return "", errTarget
		}
	default:
		return "", errTarget
	}
	return r.version(action, f.fakeSearchBinding(r), worker), nil
}

func (f FakeShares) QueueDispatchVersion(ctx context.Context, action, key string, r ShareQueueDispatch) (string, error) {
	defer f.locked("version")()
	return f.inspectQueueDispatch(ctx, action, key, r)
}

func (f FakeShares) DispatchQueue(ctx context.Context, action string, r ShareQueueDispatch) (Reference, error) {
	if !r.authorized(ctx, action) {
		return Reference{}, ErrNotApplied
	}
	keys, _ := r.keys()
	defer f.locked(action)()
	for _, key := range keys {
		if v, err := f.inspectQueueDispatch(ctx, action, key, r); err != nil || v != r.ExpectedVersion || f.Fail[key] {
			return Reference{}, ErrNotApplied
		}
	}
	if action == undoShareQueue {
		if r.Operation != "mkdir" {
			return Reference{}, ErrNotApplied
		}
		return f.retireQueueMkdir(ctx, r)
	}
	raw := f.Tasks[queueFileName]
	job := r.Job
	state := "published"
	var directory Reference
	if r.Operation == "mkdir" && action == enqueueSearch {
		binding, err := f.directoryVersion(r.Share, r.Path)
		if err != nil {
			return Reference{}, err
		}
		line := mkdirCanonicalRow(fakePrivateQueueRoot + disk.ID() + "/root")
		job = mkdirRowHash(line)
		f.Tasks[fakeQueueBinding+job] = binding
		raw = string(line)
		state = "queued"
	} else if r.Operation == "mkdir" {
		var err error
		directory, err = f.createDirectory(r.Share, r.Path)
		if err != nil {
			return Reference{}, err
		}
		delete(f.Tasks, fakeQueueBinding+job)
		raw = ""
		state = "created"
	} else if action == enqueueSearch {
		// The synthetic root has no filesystem backing. Its per-enqueue identity
		// distinguishes two intentionally identical searches in the native queue.
		line := searchQueueLine("/synthetic/queue/"+disk.ID()+"/root", r.Pattern)
		if len(raw)+len(line) > queueReadLimit {
			return Reference{}, ErrNotApplied
		}
		job = disk.Hash(bytes.TrimSuffix(line, []byte("\n")))
		f.Tasks[fakeQueueBinding+job] = f.fakeSearchBinding(r)
		raw += string(line)
		state = "queued"
	} else {
		_, raw, _ = strings.Cut(raw, "\n")
		f.Tasks["file.manager.active"] = job
		f.Tasks[fakeQueueActive] = job
		delete(f.Tasks, fakeQueueBinding+job)
	}
	f.Tasks[queueFileName] = raw
	f.Tasks["file.manager.queue.generation"] = disk.ID()
	after, err := f.fakeQueue(ctx)
	if err != nil {
		return Reference{}, err
	}
	evidence := queueDispatchReference(state, job, after.Generation)
	if state == "created" {
		for _, k := range []string{"mode", "uid", "gid"} {
			evidence.Values[k] = directory.Values[k]
		}
	}
	return evidence, nil
}

// A zero position means the stock UI already took the record. The caller
// must establish ownership of the private stage before interpreting absence.
func fakeMkdirUndoSpan(q ShareQueue, raw []byte, r ShareQueueDispatch) (queueUndoSpan, error) {
	if !jobDigest.MatchString(r.Job) || q.Generation != r.Generation {
		return queueUndoSpan{}, errTarget
	}
	if !slices.ContainsFunc(q.Items, func(item ShareQueuedJob) bool { return item.ID == r.Job }) {
		return queueUndoSpan{}, nil
	}
	span, err := q.undoSpan(raw, ShareQueueChange{Generation: r.Generation, Job: r.Job})
	if err != nil || q.Items[span.position-1].Operation != "mkdir" || (!span.tail && !span.insidePage()) {
		return queueUndoSpan{}, errTarget
	}
	return span, nil
}

func (f FakeShares) retireQueueMkdir(ctx context.Context, r ShareQueueDispatch) (Reference, error) {
	q, err := f.fakeQueue(ctx)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	raw := []byte(f.Tasks[queueFileName])
	span, err := fakeMkdirUndoSpan(q, raw, r)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	state := "abandoned"
	if span.position != 0 {
		f.Tasks[queueFileName] = string(span.result(raw))
		f.Tasks["file.manager.queue.generation"] = disk.ID()
		state = "canceled"
	}
	delete(f.Tasks, fakeQueueBinding+r.Job)
	after, err := f.fakeQueue(ctx)
	if err != nil {
		return Reference{}, err
	}
	return queueDispatchReference(state, r.Job, after.Generation), nil
}
