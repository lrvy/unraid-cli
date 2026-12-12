package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeMoverGenerationAndSupervision(t *testing.T) {
	tests := []struct{ name, script, outcome, exit string }{
		{"complete", "echo 'mover: started' >&2\necho 'mover: finished' >&2", "succeeded", "0"},
		{"no-finish", "echo 'mover: started' >&2", "unknown", "0"},
		{"native-race", "echo 'mover: already running' >&2\nexit 1", "failed", "1"},
		{"inconsistent-busy", "echo 'mover: already running' >&2\nexit 42", "unknown", "42"},
		{"nonzero", "echo 'mover: started' >&2\necho 'mover: finished' >&2\nexit 42", "unknown", "42"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			n := NativeStorage{arrayINI: filepath.Join(dir, "var.ini"), disksINI: filepath.Join(dir, "disks.ini"), moverPID: filepath.Join(dir, "mover.pid"), moverConfig: filepath.Join(dir, "config"), moverBinary: filepath.Join(dir, "native-mover"), moverBoot: func() (string, error) { return "fixture-boot", nil }}
			state := "fsState=Started\nmdState=STARTED\nshareUser=e\nmdResync=0\nmdResyncPos=0\nshareMoverActive=no\n"
			fixtureFile(t, n.arrayINI, state)
			fixtureFile(t, n.disksINI, "[disk1]\ntype=Data\nfsStatus=Mounted\nid=fixture-disk\n")
			if err = os.MkdirAll(filepath.Join(n.moverConfig, "shares"), 0700); err != nil {
				t.Fatal(err)
			}
			fixtureFile(t, filepath.Join(n.moverConfig, "share.cfg"), "shareUser=e\n")
			cfg := filepath.Join(n.moverConfig, "shares", "media.cfg")
			fixtureFile(t, cfg, "shareUseCache=yes\n")
			fixtureFile(t, n.moverBinary, "#!/bin/sh\n[ \"$#\" -eq 1 ] && [ \"$1\" = start ] || exit 42\n"+tc.script+"\n")
			if err := os.Chmod(n.moverBinary, 0700); err != nil {
				t.Fatal(err)
			}
			old, err := n.MoverVersion(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			fixtureFile(t, cfg, "shareUseCache=prefer\n")
			newVersion, err := n.MoverVersion(t.Context())
			if err != nil || old == newVersion {
				t.Fatalf("policy generation unchanged: %v", err)
			}
			id := strings.Repeat("a", 64)
			if err = n.StartMover(WithGrant(t.Context(), moverAction, []string{"share:media"}), dir, id); !errors.Is(err, ErrNotApplied) {
				t.Fatal("share grant launched host mover")
			}
			if _, err = os.Stat(filepath.Join(dir, "native-tasks")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("denied dispatch created a task")
			}
			ctx := WithGrant(context.Background(), moverAction, []string{"host"})
			supervisor, err := n.launchMover(ctx, dir, id)
			if err != nil {
				t.Fatal(err)
			}
			if err = n.StartMover(ctx, dir, id); err == nil {
				t.Error("duplicate child started")
			}
			if err := supervisor.Wait(); err != nil {
				t.Fatalf("detached supervisor exited before publishing the fixture result: %v", err)
			}
			status, ev, err := n.ObserveMover(t.Context(), dir, id)
			if err != nil || status != tc.outcome || ev.Ref != id || ev.Values["pid"] == "" || ev.Values["exit_code"] != tc.exit {
				t.Fatalf("observation %s %#v %v", status, ev, err)
			}
			fixtureFile(t, n.arrayINI, strings.Replace(state, "mdResync=0", "mdResync=1", 1))
			if _, err = n.MoverVersion(t.Context()); err == nil {
				t.Fatal("mover allowed during parity operation")
			}
		})
	}
}

func TestNativeMoverObservationPhases(t *testing.T) {
	state := t.TempDir()
	id := strings.Repeat("b", 64)
	task, err := moverRunDir(state, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(task, 0700); err != nil {
		t.Fatal(err)
	}
	storage := NativeStorage{procRoot: filepath.Join(state, "proc"), moverPID: filepath.Join(state, "global.pid"), moverBoot: func() (string, error) { return "boot", nil }}
	for _, pid := range []string{"101", "202"} {
		path := filepath.Join(storage.procRoot, pid)
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		fixtureFile(t, filepath.Join(path, "cmdline"), "/bin/bash\x00/usr/local/sbin/mover\x00start\x00")
	}
	fixtureFile(t, filepath.Join(task, "boot"), hash("boot"))
	fixtureFile(t, filepath.Join(task, "child"), "101")
	observe := func(want, exit string) {
		t.Helper()
		status, ref, err := storage.ObserveMover(t.Context(), state, id)
		if err != nil || status != want || ref.Values["pid"] != "101" || ref.Values["exit_code"] != exit {
			t.Fatalf("status %s exit %q, error %v", status, ref.Values["exit_code"], err)
		}
	}
	observe("unknown", "")
	fixtureFile(t, filepath.Join(task, "started"), "")
	fixtureFile(t, storage.moverPID, "101")
	observe("running", "")
	fixtureFile(t, storage.moverPID, "202")
	observe("unknown", "")
	fixtureFile(t, filepath.Join(task, "finished"), "")
	observe("unknown", "")
	fixtureFile(t, filepath.Join(task, "exit"), "0")
	observe("succeeded", "0")
}
