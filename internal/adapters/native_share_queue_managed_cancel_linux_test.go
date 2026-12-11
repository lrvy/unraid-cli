//go:build linux && amd64

package adapters

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func managedCancelMountPresent(t *testing.T, mount uint64) bool {
	t.Helper()
	info, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatUint(mount, 10)
	for line := range strings.SplitSeq(string(info), "\n") {
		if first, _, ok := strings.Cut(line, " "); ok && first == id {
			return true
		}
	}
	return false
}

func managedCancelAbsent(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected %s to be absent, got %v", name, err)
	}
}

// Attach the verified source just as the producer would. The generic observer
// fixture represents the work mountpoint without issuing a mount syscall.
func managedCancelKernelOrigin(t *testing.T, base string) (*mkdirCrashFixture, ShareQueueDispatch, string) {
	t.Helper()
	f, r := managedOriginFixture(t)
	for _, dir := range []string{f.stage, f.state, f.r.spool, f.r.anchors, f.n.mountPath()} {
		rel, err := filepath.Rel(base, dir)
		if err != nil || !filepath.IsLocal(rel) || rel == "." {
			t.Fatalf("fixture directory outside its private mount: %s", dir)
		}
		var stat syscall.Statfs_t
		const tmpfsMagic = 0x01021994
		if err := syscall.Statfs(dir, &stat); err != nil || stat.Type != tmpfsMagic {
			t.Fatalf("fixture directory is not on tmpfs: %s, %v", dir, err)
		}
	}
	m := &f.d.j.rec
	anchor := filepath.Join(f.r.anchors, m.ID, "work")
	source, err := os.Open(f.stage)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	placeholder, err := os.Open(anchor)
	if err != nil {
		t.Fatal(err)
	}
	workID, idErr := mkdirFileObject(placeholder)
	marked, markErr := f.d.j.has(placeholder, m.Nonce)
	placeholder.Close()
	if idErr != nil || markErr != nil || !marked || (m.AnchorWork != workID && m.Clone != workID) {
		t.Fatalf("original work placeholder lost its identity or mark: %v, %v", idErr, markErr)
	}
	m.AnchorWork = workID
	m.MountID, err = mountQueuedMkdir(source, anchor)
	if err != nil {
		t.Fatal(err)
	}
	digest := m.MountID
	// A failed assertion can leave the original clone attached. Cleanup is
	// restricted to this test's recorded mount identity and private path.
	t.Cleanup(func() {
		parked := filepath.Join(f.r.anchors, ".retire-"+m.ID, "work")
		for _, candidate := range []string{anchor, parked} {
			if st, err := os.Lstat(candidate); err == nil && st.IsDir() {
				if err := unmountQueuedMkdir(candidate, digest); err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, errTarget) {
					t.Errorf("release fixture clone: %v", err)
				}
			}
		}
	})
	m.Clone, err = mkdirPreparedClone(source, anchor, digest)
	if err != nil {
		t.Fatal(err)
	}
	f.r.unmount = unmountQueuedMkdir
	f.d.r = f.r
	job, err := f.d.spoolJob(false)
	if err != nil {
		t.Fatal(err)
	}
	defer job.Close()
	if err = job.Remove("prepared"); err != nil {
		t.Fatal(err)
	}
	m.Prepared = mkdirObject{}
	if err = mkdirSyncDir(job); err != nil {
		t.Fatal(err)
	}
	if m.Leaf != (mkdirObject{}) || m.Outcome != "" || m.ConsumerRun != "" || m.Phase != "queued" {
		t.Fatal("fixture is not an unclaimed enqueue")
	}
	managedCancelAbsent(t, filepath.Join(f.stage, queuedMkdirLeaf))
	managedCancelAbsent(t, f.target)
	if err = f.d.j.save(); err != nil {
		t.Fatal(err)
	}
	return f, r, job.Name()
}

// The journal's boot, worker and directory markers use the fixture probes.
// Both the queue file lease and the independent writable stage mount are real.
// The stock branch represents the WebGUI removing its only queued line.
func TestManagedMkdirKernelCancelHandoff(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root-owned artifacts and CAP_SYS_ADMIN")
	}
	base := t.TempDir()
	if err := syscall.Mount("tmpfs", base, "tmpfs", syscall.MS_NODEV|syscall.MS_NOSUID, "mode=0700,size=16m"); err != nil {
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			t.Skip("requires CAP_SYS_ADMIN")
		}
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := syscall.Unmount(base, 0); err != nil {
			t.Errorf("release isolated tmpfs: %v", err)
		}
	})
	if err := syscall.Mount("", base, "", syscall.MS_PRIVATE, ""); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", base)
	for _, scenario := range []string{"cli", "stock removed", "cli busy clone and restart"} {
		t.Run(scenario, func(t *testing.T) {
			f, r, spoolJob := managedCancelKernelOrigin(t, base)
			m := f.d.j.rec
			anchorJob := filepath.Join(f.r.anchors, m.ID)
			work := filepath.Join(anchorJob, "work")
			jobs := filepath.Join(f.r.spool, queueFileName)
			q, err := readShareQueue(t.Context(), jobs)
			if err != nil || len(q.Items) != 1 || q.Items[0].ID != m.Job || q.Generation != r.Generation {
				t.Fatalf("original queue: %+v, %v", q, err)
			}
			producer := f.d.ownedRequest(enqueueSearch, f.state, m.Run)
			producerCtx := managedMkdirContext(managedTestGrant(t, enqueueSearch, producer), enqueueSearch, producer)
			before, err := f.d.acceptManagedOffer(producerCtx)
			if err != nil || before.Values["state"] != "queued" || before.Ref != r.Job {
				t.Fatalf("original receipt: %+v, %v", before, err)
			}
			grant := managedTestGrant(t, undoShareQueue, r)
			r.ExpectedVersion, err = f.d.cancelVersion(grant, r)
			if err != nil {
				t.Fatal(err)
			}
			if err = f.d.reserveCancel(grant, f.state, r); err != nil {
				t.Fatal(err)
			}
			ctx := managedMkdirContext(grant, undoShareQueue, r)
			link, err := lookupManagedMkdirLink(f.state, "cancel", r.RunID)
			if err != nil || link != m.managedLink() {
				t.Fatalf("cancellation index: %+v, %v", link, err)
			}

			want := "canceled"
			first := true
			switch scenario {
			case "stock removed":
				want = "abandoned"
				if err = os.Remove(jobs); err != nil {
					t.Fatal(err)
				}
				f.reopen(t)
				first = false
			case "cli busy clone and restart":
				held, err := os.Open(work)
				if err != nil {
					t.Fatal(err)
				}
				_, cancelErr := f.d.completeCancel(ctx, r, true)
				if err = held.Close(); err != nil {
					t.Fatal(err)
				}
				if !errors.Is(cancelErr, syscall.EBUSY) || f.d.j.rec.Phase != "retiring_cancel" || f.d.j.rec.CancelResult != "canceled" {
					t.Fatalf("busy clone or lost cancellation evidence: %s, %v", f.d.j.rec.Phase, cancelErr)
				}
				f.wantObject(t, f.stage, m.Stage)
				managedCancelAbsent(t, f.target)
				f.reopen(t)
				first = false
			}
			ref, err := f.d.completeCancel(ctx, r, first)
			if err != nil || ref.Ref != m.Job || ref.Values["state"] != want {
				t.Fatalf("terminal cancellation: %+v, %v", ref, err)
			}
			after, err := readShareQueue(ctx, jobs)
			if err != nil || len(after.Items) != 0 || ref.Values["generation"] != after.Generation {
				t.Fatalf("terminal native queue: %+v, %v", after, err)
			}
			if scenario == "stock removed" {
				managedCancelAbsent(t, jobs)
			} else {
				f.wantObject(t, jobs, m.OfferObject)
			}
			if managedCancelMountPresent(t, m.Clone.Mount) {
				t.Fatal("original writable clone is still mounted")
			}
			for _, name := range []string{f.target, f.stage, spoolJob, filepath.Join(f.r.anchors, ".retire-"+m.ID),
				filepath.Join(f.r.spool, "file.manager.active"), filepath.Join(f.r.spool, "file.manager.pid")} {
				managedCancelAbsent(t, name)
			}
			st, err := os.Lstat(anchorJob)
			if err != nil || st.Mode() != 0600 || st.Sys().(*syscall.Stat_t).Uid != 0 || st.Sys().(*syscall.Stat_t).Nlink != 1 {
				t.Fatalf("root-private regular barrier: %v, %v", st, err)
			}
			tombstone := f.d.j.rec.Tombstone
			f.wantObject(t, anchorJob, tombstone)
			if b, err := os.ReadFile(anchorJob); err != nil || !bytes.Equal(b, f.d.cancelMarkerBytes()) {
				t.Fatalf("wrong saved barrier: %v", err)
			}
			if err := os.MkdirAll(filepath.Join(work, queuedMkdirLeaf), 0777); !errors.Is(err, syscall.ENOTDIR) {
				t.Fatalf("late stock mkdir was not blocked by the regular file: %v", err)
			}
			f.reopen(t)
			replay, err := f.d.completeCancel(ctx, r, false)
			if err != nil || !reflect.DeepEqual(ref, replay) {
				t.Fatalf("cancel replay: %+v, %v", replay, err)
			}
			historical, err := f.d.acceptManagedOffer(producerCtx)
			if err != nil || !reflect.DeepEqual(before, historical) {
				t.Fatalf("producer receipt changed: %+v, %v", historical, err)
			}
			f.wantObject(t, anchorJob, tombstone)
			managedCancelAbsent(t, f.target)
		})
	}
}
