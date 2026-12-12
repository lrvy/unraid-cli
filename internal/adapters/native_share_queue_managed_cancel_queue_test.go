package adapters

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// Validate the exact row/inode and post-write native queue generation on a
// scratch file. The Linux fixture separately exercises the actual kernel lease.
func TestManagedCancellationPreservesEarlierRow(t *testing.T) {
	f, req, _ := managedPresenceFixture(t)
	path := filepath.Join(f.r.spool, queueFileName)
	sibling := searchQueueLine("/mnt/private-other", "*.txt")
	row := f.d.managedRow()
	all := append(bytes.Clone(sibling), row...)
	if err := os.WriteFile(path, all, 0600); err != nil {
		t.Fatal(err)
	}
	fd, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	q, _, err := queueSnapshot(fd, path)
	if err != nil || len(q.Items) != 2 || q.Items[1].ID != req.Job {
		t.Fatal("native fixture jobs", err)
	}
	span, raw, err := f.d.cancelSpan(fd, path, q.Generation)
	if err != nil || !span.tail || span.position != 2 {
		t.Fatal("wrong native span", span, err)
	}
	gen, err := cancelManagedSpan(fd, path, raw, span)
	if err != nil || gen == q.Generation {
		t.Fatal("missing post-mutation generation", err)
	}
	next, observed, err := queueSnapshot(fd, path)
	if err != nil || len(next.Items) != 1 || next.Items[0].ID != q.Items[0].ID || !bytes.Equal(observed, sibling) || next.Generation != gen {
		t.Fatal("surviving row or identity changed", next, err)
	}
}

func TestManagedCancellationRejectsForeignInodeAndAmbiguity(t *testing.T) {
	for _, change := range []string{"duplicate", "copied queue", "stale version", "changed content", "aliased row"} {
		t.Run(change, func(t *testing.T) {
			f, req, _ := managedPresenceFixture(t)
			path := filepath.Join(f.r.spool, queueFileName)
			row := f.d.managedRow()
			switch change {
			case "duplicate":
				if err := os.WriteFile(path, bytes.Repeat(row, 2), 0600); err != nil {
					t.Fatal(err)
				}
			case "copied queue":
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, row, 0600); err != nil {
					t.Fatal(err)
				}
			case "changed content":
				if err := os.WriteFile(path, searchQueueLine("/mnt/other", "photo"), 0600); err != nil {
					t.Fatal(err)
				}
			case "aliased row":
				if err := os.WriteFile(path, append([]byte{' '}, row...), 0600); err != nil {
					t.Fatal(err)
				}
			}
			fd, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer fd.Close()
			q, before, err := queueSnapshot(fd, path)
			if err != nil {
				t.Fatal(err)
			}
			gen := q.Generation
			if change == "stale version" {
				gen = req.Job
			}
			if _, _, err = f.d.cancelSpan(fd, path, gen); err == nil {
				t.Fatal("unsafe native row selected")
			}
			got, after, err := queueSnapshot(fd, path)
			if err != nil || got.Generation != q.Generation || !bytes.Equal(before, after) {
				t.Fatal("refusal changed native queue", err)
			}
		})
	}
}
