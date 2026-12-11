package adapters

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func managedIndexFixture(t *testing.T) (string, managedMkdirLink) {
	t.Helper()
	state := t.TempDir()
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	return state, managedMkdirLink{strings.Repeat("1", 64), strings.Repeat("2", 64), "Media", "albums/New photo & video"}
}

func TestManagedMkdirIndexLookup(t *testing.T) {
	state, link := managedIndexFixture(t)
	start := strings.Repeat("3", 64)
	for _, k := range []struct{ kind, key string }{{"job", link.Job}, {"start", start}} {
		if _, err := lookupManagedMkdirLink(state, k.kind, k.key); !errors.Is(err, errNoManagedMkdir) {
			t.Fatalf("absent %s index: %v", k.kind, err)
		}
		if err := recordManagedMkdirLink(state, k.kind, k.key, link); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(state, managedMkdirIndex, k.kind+"-"+k.key)
		first, err := os.Lstat(path)
		if err != nil || first.Mode() != 0600 {
			t.Fatalf("record permissions: %v, %v", first, err)
		}
		if got, err := lookupManagedMkdirLink(state, k.kind, k.key); err != nil || got != link {
			t.Fatalf("lookup %s: %+v, %v", k.kind, got, err)
		}
		if err := recordManagedMkdirLink(state, k.kind, k.key, link); err != nil {
			t.Fatal(err)
		}
		other := link
		other.Relative = "another"
		if err := recordManagedMkdirLink(state, k.kind, k.key, other); !errors.Is(err, fs.ErrExist) {
			t.Fatalf("conflicting %s link accepted: %v", k.kind, err)
		}
		after, err := os.Lstat(path)
		if err != nil || !os.SameFile(first, after) {
			t.Fatalf("index inode replaced: %v", err)
		}
		if got, err := lookupManagedMkdirLink(state, k.kind, k.key); err != nil || got != link {
			t.Fatalf("stored %s link changed: %+v, %v", k.kind, got, err)
		}
	}
}

func TestManagedMkdirIndexInvalidKey(t *testing.T) {
	state, good := managedIndexFixture(t)
	for _, invalid := range []string{"kind", "key", "wrong job", "same enqueue and start", "bad enqueue", "bad job", "bad share", "bad relative"} {
		link, kind, key := good, "job", good.Job
		switch invalid {
		case "kind":
			kind = "../job"
		case "key":
			key = "../" + key
		case "wrong job":
			key = strings.Repeat("f", 64)
		case "same enqueue and start":
			kind, key = "start", good.EnqueueRun
		case "bad enqueue":
			link.EnqueueRun = strings.Repeat("A", 64)
		case "bad job":
			link.Job = "invalid"
		case "bad share":
			link.Share = "../Other"
		case "bad relative":
			link.Relative = "one/../two"
		}
		if err := recordManagedMkdirLink(state, kind, key, link); err == nil || errors.Is(err, errNoManagedMkdir) {
			t.Errorf("%s: %v", invalid, err)
		}
		if invalid == "kind" || invalid == "key" {
			if _, err := lookupManagedMkdirLink(state, kind, key); err == nil || errors.Is(err, errNoManagedMkdir) {
				t.Errorf("invalid lookup %s: %v", invalid, err)
			}
		}
	}
	if _, err := os.Lstat(filepath.Join(state, managedMkdirIndex)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("invalid input initialized index: %v", err)
	}
}

func TestManagedMkdirIndexRejectsUntrustedNames(t *testing.T) {
	for _, change := range []string{"missing state", "state permissions", "index permissions", "index symlink", "record permissions", "hard link", "dangling symlink", "trailing newline", "duplicate field", "wrong stored key", "truncated", "oversize"} {
		t.Run(change, func(t *testing.T) {
			state, link := managedIndexFixture(t)
			if err := recordManagedMkdirLink(state, "job", link.Job, link); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(state, managedMkdirIndex)
			path := filepath.Join(dir, "job-"+link.Job)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "missing state":
				state = filepath.Join(state, "missing")
			case "state permissions":
				err = os.Chmod(state, 0750)
			case "index permissions":
				err = os.Chmod(dir, 0770)
			case "index symlink":
				if err := os.Rename(dir, dir+"-old"); err != nil {
					t.Fatal(err)
				}
				err = os.Symlink(dir+"-old", dir)
			case "record permissions":
				err = os.Chmod(path, 0640)
			case "hard link":
				err = os.Link(path, path+"-second")
			case "dangling symlink":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				err = os.Symlink("missing", path)
			case "trailing newline":
				err = os.WriteFile(path, append(raw, '\n'), 0600)
			case "duplicate field":
				err = os.WriteFile(path, bytes.Replace(raw, []byte(`"kind":`), []byte(`"kind":"job","kind":`), 1), 0600)
			case "wrong stored key":
				err = os.WriteFile(path, bytes.Replace(raw, []byte(link.Job), []byte(strings.Repeat("f", 64)), 1), 0600)
			case "truncated":
				err = os.WriteFile(path, raw[:len(raw)-1], 0600)
			case "oversize":
				err = os.WriteFile(path, make([]byte, managedMkdirRecordLimit+1), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := lookupManagedMkdirLink(state, "job", link.Job); err == nil || errors.Is(err, errNoManagedMkdir) {
				t.Fatalf("%s treated as missing or trusted: %v", change, err)
			}
			if err := recordManagedMkdirLink(state, "job", link.Job, link); err == nil || errors.Is(err, errNoManagedMkdir) {
				t.Fatalf("%s overwritten: %v", change, err)
			}
		})
	}
}

func TestManagedMkdirIndexConcurrentPublication(t *testing.T) {
	state, link := managedIndexFixture(t)
	other := link
	other.EnqueueRun = strings.Repeat("9", 64)
	type attempt struct {
		link managedMkdirLink
		err  error
	}
	const writers = 12
	out := make(chan attempt, writers)
	gate := make(chan struct{})
	for i := range writers {
		candidate := []managedMkdirLink{link, other}[i%2]
		go func() {
			<-gate
			out <- attempt{candidate, recordManagedMkdirLink(state, "job", link.Job, candidate)}
		}()
	}
	close(gate)
	outcomes := make([]attempt, 0, writers)
	for range writers {
		outcomes = append(outcomes, <-out)
	}
	winner, err := lookupManagedMkdirLink(state, "job", link.Job)
	if err != nil || (winner != link && winner != other) {
		t.Fatalf("invalid winner: %+v, %v", winner, err)
	}
	for _, result := range outcomes {
		if result.link == winner && result.err != nil || result.link != winner && !errors.Is(result.err, fs.ErrExist) {
			t.Fatalf("writer %+v, winner %+v: %v", result.link, winner, result.err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(state, managedMkdirIndex))
	if err != nil || len(entries) != 1 {
		t.Fatalf("concurrent writers left residue: %v, %v", entries, err)
	}
}
