package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMkdirJournalPublicQueueReferences(t *testing.T) {
	f := newMkdirCrashFixture(t)
	d := &f.d
	run := d.j.rec.ID
	anchor := filepath.Join(f.r.anchors, run, "work")
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(anchor, alias); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(f.parent, "unrelated")
	encode := func(action int, source, target string) string {
		b, err := json.Marshal(searchQueueRow{Action: action, Source: source, Target: target})
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	for _, tc := range []struct {
		name, raw string
		clear     bool
	}{
		{"empty", "", true},
		{"unrelated", encode(15, other, "*.cfg"), true},
		{"delete skips ZFS sweep", strings.Replace(encode(1, other, ""), `"zfs":""`, `"zfs":"cache/other"`, 1), true},
		{"ZFS sweep unresolved", strings.Replace(encode(8, other, "/unrelated/dest"), `"zfs":""`, `"zfs":"cache/other"`, 1), false},
		{"original mkdir", encode(0, f.parent, "wanted"), true},
		{"source", encode(12, anchor, "777"), false},
		{"target", encode(8, other, anchor), false},
		{"escaped unicode ID", strings.ReplaceAll(encode(6, anchor, ""), run, fmt.Sprintf("\\u%04x%s", run[0], run[1:])), false},
		{"PHP escaped", strings.ReplaceAll(encode(15, anchor, "*.cfg"), "/", "\\/"), false},
		{"multiple sources", encode(7, other+"\r"+alias, "dest"), false},
		{"alias child", encode(6, filepath.Join(alias, "missing"), ""), false},
		{"alias in target", encode(4, other, alias), false},
		{"alias traversal", encode(8, other, alias+"/../other"), false},
		{"ancestor", encode(1, f.r.anchors, ""), false},
		{"private stage", encode(8, f.stage, other), false},
		{"same basename in a different job", encode(15, filepath.Join(f.r.anchors, "other", "work"), "*"), true},
		{"unknown nested", "{\"action\":8,\"source\":\"/x\",\"extra\":{\"target\":\"/y\"}}\n", false},
		{"duplicate", "{\"action\":8,\"source\":\"/x\",\"source\":\"/y\"}\n", false},
		{"case alias", "{\"action\":8,\"Source\":\"/x\"}\n", false},
		{"null field", "{\"action\":8,\"source\":\"/x\",\"target\":null}\n", false},
		{"malformed", "{\"action\":8,\n", false},
		{"incomplete", strings.TrimSuffix(encode(15, other, "*"), "\n"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(f.r.spool, queueFileName), []byte(tc.raw), 0600); err != nil {
				t.Fatal(err)
			}
			if err := d.publicQueueClear(t.Context()); (err == nil) != tc.clear {
				t.Fatalf("clear %v, error %v", tc.clear, err)
			}
		})
	}
}

func TestMkdirJournalPublicQueueState(t *testing.T) {
	f := newMkdirCrashFixture(t)
	for _, name := range []string{"file.manager.active", "file.manager.pid"} {
		path := filepath.Join(f.r.spool, name)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := f.d.publicQueueClear(t.Context()); err == nil {
			t.Fatalf("accepted %s", name)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := f.d.publicQueueClear(ctx); err == nil {
		t.Fatal("accepted cancelled context")
	}
	q := filepath.Join(f.r.spool, queueFileName)
	if err := os.Symlink(filepath.Join(f.r.spool, "missing"), q); err != nil {
		t.Fatal(err)
	}
	if err := f.d.publicQueueClear(t.Context()); err == nil {
		t.Fatal("accepted symlinked public queue")
	}
}
