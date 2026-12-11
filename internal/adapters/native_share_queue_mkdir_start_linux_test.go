package adapters

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// No fake worker or private mount is needed to test transferring the two
// spool inodes. The production publisher uses a real Linux file lease and
// RENAME_NOREPLACE. Only the independently validated prepared bytes may run.
func TestShareQueueMkdirSpoolPublish(t *testing.T) {
	const raw = `{"action":0,"title":"Create","source":"/mnt/user/safe/parent","target":"leaf","H":"","sparse":"","exist":"","zfs":"","task":"Create"}` + "\n"
	for _, scenario := range []string{"normal", "existing_reader", "existing_active", "sibling", "path_replaced", "missing_prepared", "foreign_claim"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			job := filepath.Join(dir, "private")
			if err := os.Mkdir(job, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, queueFileName)
			claim := filepath.Join(job, "queue-claim")
			active := filepath.Join(dir, "file.manager.active")
			prepared := filepath.Join(job, "prepared")
			body := []byte(raw)
			if scenario == "sibling" {
				body = append(body, []byte(queueFirst)...)
			}
			if err := os.WriteFile(path, body, 0600); err != nil {
				t.Fatal(err)
			}
			canonical := []byte("pinned canonical directory row")
			if scenario != "missing_prepared" {
				if err := os.WriteFile(prepared, canonical, 0600); err != nil {
					t.Fatal(err)
				}
			}
			f, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			q, _, err := queueSnapshot(f, path)
			if err != nil {
				t.Fatal(err)
			}
			req := ShareQueueDispatch{Share: "safe", Path: "parent/leaf", Operation: "mkdir", Job: q.Items[0].ID, Generation: q.Generation}
			s := shareSearchSpool{dir: dir, lease: acquireShareQueueLease}
			switch scenario {
			case "existing_reader":
				other, err := os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				defer other.Close()
			case "existing_active":
				if err = os.WriteFile(active, []byte("independent worker"), 0600); err != nil {
					t.Fatal(err)
				}
			case "foreign_claim":
				if err = os.WriteFile(claim, []byte(queueFirst), 0600); err != nil {
					t.Fatal(err)
				}
			case "path_replaced":
				if err = os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				body = []byte(queueFirst)
				if err = os.WriteFile(path, body, 0600); err != nil {
					t.Fatal(err)
				}
			}
			published, err := s.publishMkdir(t.Context(), f, NativeShares{}, req, []byte(raw), path, claim, prepared)
			if scenario == "normal" {
				if !published || err != nil {
					t.Fatal(published, err)
				}
				activeBytes, e := os.ReadFile(active)
				if e != nil || !bytes.Equal(activeBytes, canonical) {
					t.Fatal("wrong worker record", e)
				}
				captured, e := os.ReadFile(claim)
				if e != nil || !bytes.Equal(captured, body) {
					t.Fatal("wrong queue claim", e)
				}
				if _, err = os.Lstat(path); !os.IsNotExist(err) {
					t.Fatal("left public job", err)
				}
				return
			}
			if err == nil || published {
				t.Fatal("accepted conflicting queue")
			}
			unchanged, e := os.ReadFile(path)
			if e != nil || !bytes.Equal(unchanged, body) {
				t.Fatal("changed public queue", e)
			}
			if scenario == "existing_active" {
				b, e := os.ReadFile(active)
				if e != nil || string(b) != "independent worker" {
					t.Fatal("changed active")
				}
			} else if _, e := os.Lstat(active); !os.IsNotExist(e) {
				t.Fatal("unexpected active", e)
			}
			if scenario == "foreign_claim" {
				b, e := os.ReadFile(claim)
				if e != nil || string(b) != queueFirst {
					t.Fatal("clobbered claim", e)
				}
			} else if _, e := os.Lstat(claim); !os.IsNotExist(e) {
				t.Fatal("unexpected claim", e)
			}
		})
	}
}
