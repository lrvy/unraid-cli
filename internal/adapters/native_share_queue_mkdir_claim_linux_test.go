package adapters

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func TestShareQueueMkdirClaimIdentity(t *testing.T) {
	const line = `{"action":0,"title":"Create","source":"/mnt/user/sample/parent","target":"child","H":"","sparse":"","exist":"","zfs":"","task":"Create"}`
	for _, scenario := range []string{"matching", "legacy", "same_bytes_replaced", "new_public_queue"} {
		t.Run(scenario, func(t *testing.T) {
			spool := shareSearchSpool{dir: t.TempDir(), lease: acquireShareQueueLease}
			job := t.TempDir()
			req := ShareQueueDispatch{Operation: "mkdir", Share: "sample", Path: "parent/child", Job: disk.Hash([]byte(line))}
			ev := mkdirRecoveryEvidence{State: "restore_eligible", Prepared: filepath.Join(job, "prepared")}
			claim := filepath.Join(job, "queue-claim")
			path := filepath.Join(spool.dir, queueFileName)
			body := []byte(line + "\n")
			if err := os.WriteFile(claim, body, 0600); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(claim)
			if err != nil {
				t.Fatal(err)
			}
			ev.QueueObject, err = mkdirFileObject(f)
			if err != nil {
				f.Close()
				t.Fatal(err)
			}
			if scenario == "same_bytes_replaced" {
				// Keeping the inode open across unlink prevents inode reuse here.
				if err = os.Remove(claim); err == nil {
					err = os.WriteFile(claim, body, 0600)
				}
				if err != nil {
					f.Close()
					t.Fatal(err)
				}
			}
			f.Close()
			if scenario == "legacy" {
				ev.QueueObject = mkdirObject{}
			}
			if scenario == "new_public_queue" {
				if err = os.WriteFile(path, []byte(queueLast), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = spool.resolveMkdirClaim(NativeShares{}, req, ev, true)
			if scenario == "matching" {
				if err != nil {
					t.Fatal(err)
				}
				b, err := os.ReadFile(path)
				if err != nil || string(b) != string(body) {
					t.Fatal("missing restored job", err)
				}
				return
			}
			if err == nil {
				t.Fatal("restored a mismatched claim")
			}
			b, err := os.ReadFile(claim)
			if err != nil || string(b) != string(body) {
				t.Fatal("changed retained claim", err)
			}
			if scenario == "new_public_queue" {
				b, err = os.ReadFile(path)
				if err != nil || string(b) != queueLast {
					t.Fatal("public queue changed", err)
				}
			} else if _, err = os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("unexpected public job", err)
			}
		})
	}
}
