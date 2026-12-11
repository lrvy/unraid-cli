package adapters

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// publishMulti creates the actual journal before entering commit and removes
// it after commit returns. Stop the child at the three intervening states.
// For the middle state, run the same one-page kernel splice as publishMulti,
// then exit before its activation rename. The other states bracket the
// unmodified publication callback.
type interruptMultiQueueLease struct {
	shareQueueLease
	phase string
	file  *os.File
	span  queueUndoSpan
}

func (l interruptMultiQueueLease) commit(publish func() error) error {
	return l.shareQueueLease.commit(func() error {
		switch l.phase {
		case "before-mask":
		case "after-mask":
			padding := bytes.Repeat([]byte(" "), l.span.end-l.span.start)
			if err := writeQueueSpan(l.file, l.span, padding); err != nil {
				return err
			}
		case "after-publish":
			if err := publish(); err != nil {
				return err
			}
		default:
			return errors.New("invalid queue interruption phase")
		}
		os.Exit(91)
		return nil
	})
}

const multiDeathPhase = "UNRAID_TEST_MULTIQUEUE_EXIT_PHASE"
const multiDeathDir = "UNRAID_TEST_MULTIQUEUE_DIR"
const thirdQueueRow = "{\"action\":15,\"source\":\"/mnt/user/archive\",\"target\":\"*.log\"}\n"
const appendedQueueRow = "{\"action\":15,\"source\":\"/mnt/user/fourth\",\"target\":\"*.zip\"}\n"

func runMultiQueueChild(t *testing.T, phase, dir string) {
	t.Helper()
	if filepath.Dir(dir) != "/dev/shm" || !strings.HasPrefix(filepath.Base(dir), "unraid-queue-multi-") || trustedSearchDir(dir) != nil || trustedSearchDir(filepath.Join(dir, "job")) != nil {
		t.Fatal("invalid child test directory")
	}
	s := shareSearchSpool{dir: dir, lease: acquireShareQueueLease}
	path := filepath.Join(dir, queueFileName)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lease, err := acquireShareQueueLease(f)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.close()
	q, raw, err := queueSnapshot(f, path)
	if err != nil || len(q.Items) != 3 {
		t.Fatalf("queue snapshot: %v %v", q, err)
	}
	span, err := dispatchHead(q, raw, ShareQueueDispatch{Generation: q.Generation, Job: q.Items[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	err = s.publishMulti(t.Context(), f, interruptMultiQueueLease{lease, phase, f, span}, filepath.Join(dir, "job"), q, raw, span)
	t.Fatalf("child did not exit at %s: %v", phase, err)
}

func TestLinuxShareQueueMultiProcessRecovery(t *testing.T) {
	if phase := os.Getenv(multiDeathPhase); phase != "" {
		runMultiQueueChild(t, phase, os.Getenv(multiDeathDir))
		return
	}
	for _, tc := range []struct {
		name, phase, drift string
	}{
		{"journal_precedes_mask", "before-mask", ""},
		{"restore_original", "after-mask", ""},
		{"preserve_later_append", "after-mask", "append"},
		{"wait_for_external_active", "after-mask", "occupied"},
		{"retain_conflict_on_changed_third_record", "after-mask", "suffix"},
		{"refuse_replaced_queue_inode", "after-mask", "inode"},
		{"committed_active", "after-publish", ""},
		{"worker_consumed_active", "after-publish", "consumed"},
		{"later_active_is_untouched", "after-publish", "other-active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/dev/shm", "unraid-queue-multi-")
			if err != nil {
				t.Skipf("tmpfs unavailable: %v", err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			job := filepath.Join(dir, "job")
			if err = os.Mkdir(job, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, queueFileName)
			active := filepath.Join(dir, "file.manager.active")
			prepared := filepath.Join(job, "prepared")
			journal := filepath.Join(job, "head-journal")
			head := string(searchQueueLine("/mnt/user/example", "*.cfg"))
			// Prior non-tail removals can already have padded the head well
			// beyond a page. Only this record's JSON and LF need restoration.
			prefix := strings.Repeat(" ", os.Getpagesize()+3)
			before := prefix + head + queueLast + thirdQueueRow
			masked := prefix + strings.Repeat(" ", len(head)) + queueLast + thirdQueueRow
			pub := string(searchQueueLine(filepath.Join(job, "root"), "*.cfg"))
			write := func(file, body string) {
				t.Helper()
				if err := os.WriteFile(file, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			check := func(file, want string) {
				t.Helper()
				got, err := os.ReadFile(file)
				if err != nil || string(got) != want {
					t.Fatalf("%s bytes differ, size %d want %d, err %v", filepath.Base(file), len(got), len(want), err)
				}
			}
			absent := func(file string) {
				t.Helper()
				if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("%s must be absent: %v", filepath.Base(file), err)
				}
			}
			write(path, before)
			write(prepared, pub)
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLinuxShareQueueMultiProcessRecovery$")
			cmd.Env = append(os.Environ(), multiDeathPhase+"="+tc.phase, multiDeathDir+"="+dir)
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 91 {
				t.Fatalf("child missed interruption boundary: %v %s", err, out)
			}
			if _, err = os.Stat(journal); err != nil {
				t.Fatal("missing write-ahead journal", err)
			}

			want := before
			if tc.phase == "before-mask" {
				check(path, before)
			} else {
				check(path, masked)
			}
			if tc.phase == "after-publish" {
				absent(prepared)
				check(active, pub)
				want = masked
			} else {
				check(prepared, pub)
				absent(active)
			}
			switch tc.drift {
			case "append":
				f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.WriteString(appendedQueueRow)
				if e := f.Close(); err == nil {
					err = e
				}
				if err != nil {
					t.Fatal(err)
				}
				want += appendedQueueRow
			case "suffix":
				want = strings.Replace(masked, "*.log", "*.old", 1)
				write(path, want) // same inode, same length, same first surviving job
			case "inode":
				if err = os.Rename(path, path+".previous"); err != nil {
					t.Fatal(err)
				}
				want = masked
				write(path, want)
			case "occupied":
				want = masked
				write(active, thirdQueueRow)
			case "consumed", "other-active":
				if err = os.Remove(active); err != nil {
					t.Fatal(err)
				}
				if tc.drift == "other-active" {
					write(active, thirdQueueRow)
				}
			}
			s := shareSearchSpool{dir: dir, lease: acquireShareQueueLease}
			for range 2 {
				err = s.recoverMulti(job)
				if tc.drift == "suffix" || tc.drift == "inode" || tc.drift == "occupied" {
					if err == nil {
						t.Fatal("recovery accepted a changed queue")
					}
					if _, e := os.Stat(journal); e != nil {
						t.Fatal("lost conflict journal", e)
					}
					check(prepared, pub)
				} else {
					if err != nil {
						t.Fatal(err)
					}
					absent(journal)
					absent(prepared)
				}
				check(path, want)
				switch {
				case tc.drift == "other-active" || tc.drift == "occupied":
					check(active, thirdQueueRow)
				case tc.phase == "after-publish" && tc.drift != "consumed":
					check(active, pub)
				default:
					absent(active)
				}
			}
		})
	}
}
