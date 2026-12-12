package adapters

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestMkdirJournalObservesOnlyTheClaimedInode(t *testing.T) {
	for _, which := range []string{"renamed", "copied", "disappeared"} {
		t.Run(which, func(t *testing.T) {
			f, dir := mkdirCleanFixture(t, true)
			prepared := filepath.Join(dir, "prepared")
			active := filepath.Join(f.r.spool, "file.manager.active")
			keep, err := os.Open(prepared)
			if err != nil {
				t.Fatal(err)
			}
			defer keep.Close()
			if which == "renamed" {
				if err = queueRelocate(prepared, active); err != nil {
					t.Fatal(err)
				}
			} else {
				if err = os.Remove(prepared); err != nil {
					t.Fatal(err)
				}
				if which == "copied" {
					if err = os.WriteFile(active, mkdirCanonicalRow(filepath.Join(f.r.anchors, f.d.j.rec.ID, "work")), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			err = f.d.ObservePublished(f.grant)
			if which == "renamed" {
				if err != nil {
					t.Fatal(err)
				}
				f.reopen(t)
				ev, err := f.d.evidence(f.grant)
				if err != nil || ev.State != "active" || ev.Phase != "published" || ev.Prepared != prepared || ev.Retired {
					t.Fatalf("publication receipt %+v %v", ev, err)
				}
			} else {
				if err == nil {
					t.Fatal("supplied no proof of activation but got success")
				}
				f.reopen(t)
				ev, err := f.d.evidence(f.grant)
				if err != nil || ev.State != "uncertain" || ev.Phase != "armed" || ev.Prepared != prepared || ev.Retired {
					t.Fatalf("unknown delivery %+v %v", ev, err)
				}
				if _, err = f.d.Finish(f.grant); err == nil {
					t.Fatal("finished without activation or worker output")
				}
				if _, err = os.Lstat(f.target); !errors.Is(err, fs.ErrNotExist) {
					t.Fatal("destination mutated", err)
				}
			}
		})
	}
}
func TestMkdirJournalRetiredReceipt(t *testing.T) {
	f, _ := mkdirCleanFixture(t, false)
	ev, err := f.d.evidence(f.grant)
	if err != nil || ev.Phase != "committed" || ev.Retired || ev.Prepared == "" {
		t.Fatalf("premature retirement %+v %v", ev, err)
	}
	if err = f.d.clean(f.grant); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	final, err := f.d.evidence(f.grant)
	if err != nil || final.Phase != "committed" || final.State != "committed" || !final.Retired || final.Prepared != "" || final.Reference.Ref != ev.Reference.Ref {
		t.Fatalf("lost terminal evidence %+v %v", final, err)
	}
}

func TestMkdirJournalBindsOriginalQueue(t *testing.T) {
	for _, which := range []string{"original", "replaced queue", "copied handle", "stale generation", "different destination", "existing claim", "after publication", "old intent"} {
		t.Run(which, func(t *testing.T) {
			f, spoolJob := mkdirCleanFixture(t, true)
			j := f.d.j
			if which == "old intent" {
				// Older journal records omit QueueObject entirely.
				raw, err := j.dir.ReadFile("intent")
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err = json.Unmarshal(raw, &fields); err != nil {
					t.Fatal(err)
				}
				delete(fields, "QueueObject")
				raw, err = json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				if err = j.dir.WriteFile("intent", raw, 0600); err != nil {
					t.Fatal(err)
				}
				f.reopen(t)
				ev, err := f.d.evidence(f.grant)
				if err != nil || ev.QueueObject != (mkdirObject{}) || ev.State != "restore_eligible" {
					t.Fatalf("legacy recovery %+v %v", ev, err)
				}
				return
			}
			original := searchQueueRow{Action: 0, Title: "Create", Source: filepath.Join(f.n.mountPath(), "user", j.rec.Share, "album"), Target: "wanted", Task: "Create"}
			if which == "different destination" {
				original.Target = "different"
			}
			row, err := json.Marshal(original)
			if err != nil {
				t.Fatal(err)
			}
			row = append(row, '\n')
			qpath := filepath.Join(f.r.spool, queueFileName)
			if err = os.WriteFile(qpath, row, 0600); err != nil {
				t.Fatal(err)
			}
			queue, err := os.Open(qpath)
			if err != nil {
				t.Fatal(err)
			}
			defer queue.Close()
			q, _, err := queueSnapshot(queue, qpath)
			if err != nil {
				t.Fatal(err)
			}
			j.rec.Generation, j.rec.Job = q.Generation, q.Items[0].ID
			f.d.pending, err = os.Open(filepath.Join(spoolJob, "prepared"))
			if err != nil {
				t.Fatal(err)
			}
			switch which {
			case "replaced queue":
				if err = os.Rename(qpath, qpath+".old"); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(qpath, row, 0600); err != nil {
					t.Fatal(err)
				}
			case "copied handle":
				copyPath := filepath.Join(f.r.spool, "copy")
				if err = os.WriteFile(copyPath, row, 0600); err != nil {
					t.Fatal(err)
				}
				queue, err = os.Open(copyPath)
				if err != nil {
					t.Fatal(err)
				}
				defer queue.Close()
			case "stale generation":
				j.rec.Generation = j.rec.Job
			case "existing claim":
				if err = os.WriteFile(filepath.Join(spoolJob, "queue-claim"), row, 0600); err != nil {
					t.Fatal(err)
				}
			case "after publication":
				j.rec.Phase = "published"
			}
			if err = j.save(); err != nil {
				t.Fatal(err)
			}
			err = f.d.BindOriginalQueue(queue)
			if which != "original" {
				if err == nil || j.rec.QueueObject != (mkdirObject{}) {
					t.Fatalf("accepted %s: %v", which, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want, err := mkdirFileObject(queue)
			if err != nil {
				t.Fatal(err)
			}
			if err = f.d.BindOriginalQueue(queue); err != nil {
				t.Fatal("idempotent bind", err)
			}
			claim := filepath.Join(spoolJob, "queue-claim")
			if err = os.Rename(qpath, claim); err != nil {
				t.Fatal(err)
			}
			f.reopen(t)
			ev, err := f.d.evidence(f.grant)
			if err != nil || ev.QueueObject != want {
				t.Fatalf("lost original identity: %+v %v", ev.QueueObject, err)
			}
			// Keep the original linked to prevent inode recycling, then replace
			// the claim with an independent file containing the identical row.
			if err = os.Rename(claim, claim+".old"); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(claim, row, 0600); err != nil {
				t.Fatal(err)
			}
			replacement, err := os.Open(claim)
			if err != nil {
				t.Fatal(err)
			}
			defer replacement.Close()
			got, err := mkdirFileObject(replacement)
			if err != nil || got == ev.QueueObject {
				t.Fatal("replacement authenticated", err)
			}
		})
	}
}
