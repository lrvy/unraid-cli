package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParityControlNativeTransitions(t *testing.T) {
	for _, tc := range []struct {
		op, cmd                            string
		args                               []string
		active, pos, afterActive, afterPos string
	}{
		{"pause", parityControl, []string{"pause"}, "100", "4", "0", "8"},
		{"resume", parityControl, []string{"resume"}, "0", "4", "100", "8"},
		{"start", mdcmd, []string{"check", "NOCORRECT"}, "0", "0", "100", "4"},
		{"stop", mdcmd, []string{"nocheck"}, "0", "4", "0", "0"},
	} {
		t.Run(tc.op, func(t *testing.T) {
			active, pos := tc.active, tc.pos
			var changes, reads int
			n := NativeStorage{tool: func(ctx context.Context, cmd string, args ...string) (string, error) {
				if cmd == mdcmd && slices.Equal(args, []string{"status"}) {
					reads++
					return parityFixture(active, pos, "check P Q"), nil
				}
				if cmd != tc.cmd || !slices.Equal(args, tc.args) {
					t.Fatalf("unexpected native call %s %q", cmd, args)
				}
				changes++
				active, pos = tc.afterActive, tc.afterPos
				return "OK", nil
			}}
			action := "storage.parity." + tc.op
			wrong := WithGrant(t.Context(), action, []string{"disk:other"})
			if _, err := n.ChangeParity(wrong, tc.op); err == nil || reads != 0 {
				t.Fatal("unauthorized read or write")
			}
			ctx := WithGrant(t.Context(), action, []string{"host"})
			v, err := n.HostStorageVersion(ctx, action)
			if v == "" || err != nil {
				t.Fatalf("preflight %q %v", v, err)
			}
			first, err := n.ChangeParity(ctx, tc.op)
			if err != nil || first.Ref == "" {
				t.Fatalf("native readback: %v %v", first, err)
			}
			second, err := n.ChangeParity(ctx, tc.op)
			if err != nil || first.Ref != second.Ref || changes != 1 {
				t.Fatalf("repeat ref=%v, writes=%d, err=%v", second, changes, err)
			}
		})
	}
}

func parityFixture(active, pos, kind string) string {
	return fmt.Sprintf("mdState=STARTED\nmdResync=%s\nmdResyncPos=%s\nmdResyncAction=%s\nmdResyncSize=1000\nmdResyncCorr=0\nsbSynced=1700\ndiskId.1=serial-1\n", active, pos, kind)
}

func TestParityPreconditionsAndReadback(t *testing.T) {
	for _, tc := range []struct{ op, active, pos, kind string }{
		{"pause", "0", "0", "check P"}, {"resume", "0", "0", "check P"}, {"pause", "100", "3", "recon P"}, {"pause", "100", "3", "clear"},
		{"pause", "100", "3", "check"}, {"resume", "0", "bad", "check P"}, {"stop", "100", "3", "recon 1"}, {"start", "0", "3", "check P"},
	} {
		t.Run(strings.Join([]string{tc.op, tc.active, tc.pos, tc.kind}, "/"), func(t *testing.T) {
			n := NativeStorage{tool: mockTool(t, toolReply{[]string{mdcmd, "status"}, parityFixture(tc.active, tc.pos, tc.kind), nil})}
			ctx := WithGrant(t.Context(), "storage.parity."+tc.op, []string{"host"})
			if _, err := n.ChangeParity(ctx, tc.op); !errors.Is(err, ErrNotApplied) {
				t.Fatalf("unsafe dispatch: %v", err)
			}
		})
	}

	for _, changed := range []string{parityFixture("100", "10", "check P"), parityFixture("0", "0", "check P"), parityFixture("0", "3", "check P"), parityFixture("0", "10", "recon P"), strings.ReplaceAll(parityFixture("0", "10", "check P"), "serial-1", "serial-2")} {
		ctx, cancel := context.WithCancel(t.Context())
		n := NativeStorage{tool: func(ctx context.Context, cmd string, args ...string) (string, error) {
			if cmd == parityControl {
				cancel()
				return "accepted", nil
			}
			if ctx.Err() != nil {
				return changed, nil
			}
			return parityFixture("100", "8", "check P"), nil
		}}
		ref, err := n.ChangeParity(WithGrant(ctx, "storage.parity.pause", []string{"host"}), "pause")
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNotApplied) || ref.Ref != "" {
			t.Fatalf("claimed pause: %v, %v", ref, err)
		}
	}
}

func TestParityPlanBindsPhaseAndJobWithoutBindingProgress(t *testing.T) {
	state := parityFixture("100", "3", "check P")
	n := NativeStorage{tool: func(context.Context, string, ...string) (string, error) { return state, nil }}
	version := func() string {
		t.Helper()
		v, err := n.HostStorageVersion(t.Context(), "storage.parity.pause")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	first := version()
	state = parityFixture("100", "4", "check P")
	if version() != first {
		t.Fatal("changed plan while the same check advanced")
	}
	for _, value := range []string{parityFixture("0", "4", "check P"), strings.ReplaceAll(state, "1700", "1800"), strings.ReplaceAll(state, "serial-1", "serial-2")} {
		state = value
		if version() == first {
			t.Fatal("ignored changed check identity or phase")
		}
	}
}

const readyArray = "configValid=yes\nsbClean=yes\nmdNumDisabled=0\nmdNumInvalid=0\nmdNumMissing=0\nmdResyncAction=check P\nmdResync=0\nmdResyncPos=0\nshareMoverActive=no\nstartMode=Normal\n"
const readyDisk = "[disk1]\ntype=Data\nid=serial-1\ndevice=sdb\nstatus=DISK_OK\nfsType=xfs\n"

func TestArrayStartsWithNewDisks(t *testing.T) {
	// A fresh configuration reports DISK_NEW until the first build clears it.
	dir := t.TempDir()
	n := NativeStorage{arrayINI: filepath.Join(dir, "var.ini"), disksINI: filepath.Join(dir, "disks.ini"), moverPID: filepath.Join(dir, "mover.pid"), tool: mockTool(t)}
	fixtureFile(t, n.disksINI, strings.ReplaceAll(readyDisk, "status=DISK_OK", "status=DISK_NEW"))
	fixtureFile(t, n.arrayINI, "mdState=NEW_ARRAY\nfsState=Stopped\n"+strings.ReplaceAll(readyArray, "check P", "recon P"))
	if _, err := n.HostStorageVersion(t.Context(), "storage.array.start"); err != nil {
		t.Fatalf("preflight refused DISK_NEW: %v", err)
	}
	// A genuinely broken disk still blocks it.
	fixtureFile(t, n.disksINI, strings.ReplaceAll(readyDisk, "status=DISK_OK", "status=DISK_INVALID"))
	if _, err := n.HostStorageVersion(t.Context(), "storage.array.start"); err == nil {
		t.Fatal("preflight accepted DISK_INVALID")
	}
}

func TestArrayStartsAfterInitWithPendingParityBuild(t *testing.T) {
	// cmdInit leaves NEW_ARRAY behind with "recon P" planned and an idle
	// resync counter; that array must start, and a STOPPED one behaves alike.
	dir := t.TempDir()
	n := NativeStorage{arrayINI: filepath.Join(dir, "var.ini"), disksINI: filepath.Join(dir, "disks.ini"), moverPID: filepath.Join(dir, "mover.pid"), tool: mockTool(t)}
	fixtureFile(t, n.disksINI, readyDisk)
	for _, state := range []string{
		"mdState=NEW_ARRAY\nfsState=Stopped\n" + strings.ReplaceAll(readyArray, "check P", "recon P"),
		"mdState=STOPPED\nfsState=Stopped\n" + strings.ReplaceAll(readyArray, "check P", "recon P"),
		"mdState=STOPPED\nfsState=Stopped\n" + strings.ReplaceAll(readyArray, "check P", "clear"),
	} {
		fixtureFile(t, n.arrayINI, state)
		if _, err := n.HostStorageVersion(t.Context(), "storage.array.start"); err != nil {
			t.Fatalf("preflight refused a planned build: %q", state)
		}
	}
	// An active reconstruction still blocks the start.
	fixtureFile(t, n.arrayINI, strings.Replace("mdState=STOPPED\nfsState=Stopped\n"+strings.ReplaceAll(readyArray, "check P", "recon P"), "mdResync=0", "mdResync=100", 1))
	if _, err := n.HostStorageVersion(t.Context(), "storage.array.start"); err == nil {
		t.Fatal("preflight accepted an active reconstruction")
	}
}

func TestArrayRefusesUnsafeOrUnverifiableJobs(t *testing.T) {
	dir := t.TempDir()
	n := NativeStorage{arrayINI: filepath.Join(dir, "var.ini"), disksINI: filepath.Join(dir, "disks.ini"), moverPID: filepath.Join(dir, "mover.pid"), tool: mockTool(t)}
	fixtureFile(t, n.disksINI, readyDisk)
	stopped := "mdState=STOPPED\nfsState=Stopped\n" + readyArray
	started := "mdState=STARTED\nfsState=Started\n" + readyArray
	for _, tc := range []struct {
		start       bool
		state, disk string
	}{
		{false, strings.ReplaceAll(started, "mdResync=0", "mdResync=100"), readyDisk},
		{false, strings.ReplaceAll(started, "mdResyncPos=0", "mdResyncPos=12"), readyDisk},
		{false, strings.ReplaceAll(started, "shareMoverActive=no", "shareMoverActive=yes"), readyDisk},
		{false, strings.ReplaceAll(started, "mdResyncPos=0", ""), readyDisk},
		{true, stopped, strings.ReplaceAll(readyDisk, "status=DISK_OK", "status=DISK_DSBL")},
		{true, stopped, strings.ReplaceAll(readyDisk, "status=DISK_OK", "status=DISK_INVALID")},
		{true, strings.ReplaceAll(stopped, "sbClean=yes", "sbClean=no"), readyDisk},
		{true, stopped, readyDisk + "[cache]\ntype=Cache\nstatus=DISK_NP_MISSING\n"},
		{true, stopped, strings.ReplaceAll(readyDisk, "fsType=xfs", "fsType=luks:xfs\nluksState=2")},
		{true, strings.ReplaceAll(started, "startMode=Normal", "startMode=Maintenance"), readyDisk},
	} {
		fixtureFile(t, n.arrayINI, tc.state)
		fixtureFile(t, n.disksINI, tc.disk)
		action := verb("storage.array", tc.start)
		if _, err := n.HostStorageVersion(t.Context(), action); err == nil {
			t.Fatalf("preflight accepted unsafe %s", action)
		}
		if _, err := n.ChangeArray(WithGrant(t.Context(), action, []string{"host"}), tc.start); !errors.Is(err, ErrNotApplied) {
			t.Fatalf("dispatch %s: %v", action, err)
		}
	}
	fixtureFile(t, n.arrayINI, started)
	fixtureFile(t, n.disksINI, readyDisk)
	n.procRoot = dir
	for _, pid := range []string{"self", "123"} {
		if err := os.Mkdir(filepath.Join(dir, pid), 0700); err != nil {
			t.Fatal(err)
		}
	}
	fixtureFile(t, filepath.Join(dir, "self", "cmdline"), "agent")
	fixtureFile(t, n.moverPID, "123")
	fixtureFile(t, filepath.Join(dir, "123", "cmdline"), "bash\x00/usr/local/sbin/mover\x00start\x00")
	if _, err := n.HostStorageVersion(t.Context(), "storage.array.stop"); err == nil {
		t.Fatal("ignored active mover")
	}
	fixtureFile(t, filepath.Join(dir, "123", "cmdline"), "/usr/bin/mover-helper\x00")
	if _, err := n.HostStorageVersion(t.Context(), "storage.array.stop"); err != nil {
		t.Fatalf("reused mover PID blocked stop: %v", err)
	}
	fixtureFile(t, n.moverPID, "456")
	if _, err := n.HostStorageVersion(t.Context(), "storage.array.stop"); err != nil {
		t.Fatalf("dead mover PID blocked stop: %v", err)
	}
	fixtureFile(t, n.moverPID, "../invalid")
	if _, err := n.HostStorageVersion(t.Context(), "storage.array.stop"); err == nil {
		t.Fatal("accepted malformed PID")
	}
}

func TestArrayVersionBindsSlotsAndIgnoresIOCounters(t *testing.T) {
	dir := t.TempDir()
	n := NativeStorage{arrayINI: filepath.Join(dir, "var.ini"), disksINI: filepath.Join(dir, "disks.ini"), tool: mockTool(t)}
	fixtureFile(t, n.arrayINI, "mdState=STOPPED\nfsState=Stopped\n"+readyArray)
	read := func(row string) string {
		t.Helper()
		fixtureFile(t, n.disksINI, row)
		v, err := n.HostStorageVersion(t.Context(), "storage.array.start")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := read(readyDisk + "numReads=2\n")
	if before != read(readyDisk+"numReads=3\n") {
		t.Fatal("IO invalidated stable slot assignment")
	}
	if before == read(strings.ReplaceAll(readyDisk, "serial-1", "serial-2")) {
		t.Fatal("replacement disk reused plan")
	}
	if before == read(strings.ReplaceAll(readyDisk, "fsType=xfs", "fsType=luks:xfs\nluksState=1")) {
		t.Fatal("key-ready encrypted disk reused plain slot plan")
	}
}

func TestArrayCommandAcceptanceWithoutCompleteReadback(t *testing.T) {
	dir := t.TempDir()
	n := NativeStorage{arrayINI: filepath.Join(dir, "var.ini"), disksINI: filepath.Join(dir, "disks.ini")}
	fixtureFile(t, n.arrayINI, "mdState=STOPPED\nfsState=Stopped\n"+readyArray)
	fixtureFile(t, n.disksINI, readyDisk)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n.tool = func(context.Context, string, ...string) (string, error) {
		fixtureFile(t, n.arrayINI, "mdState=STARTED\nfsState=Starting\n")
		cancel()
		return "accepted", nil
	}
	ref, err := n.ChangeArray(WithGrant(ctx, "storage.array.start", []string{"host"}), true)
	if ref.Ref != "" || !errors.Is(err, context.Canceled) || errors.Is(err, ErrNotApplied) {
		t.Fatalf("reported unverified success or safe retry: %v %v", ref, err)
	}
}

func TestNativeParityHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "parity-checks.log")
	n := NativeStorage{historyLog: path}
	out, err := n.ParityHistory(t.Context())
	if err != nil || out.Items == nil || len(out.Items) != 0 {
		t.Fatalf("empty history: %+v %v", out, err)
	}
	fixtureFile(t, path, "2020 Apr 12 19:14:19|3200|850 MB/s|0\n\n2026 Dec 04 01:20:30|30|0|-4|1|check P Q|1200000\n")
	out, err = n.ParityHistory(t.Context())
	if err != nil || len(out.Items) != 2 || out.Items[0].Status != "-4" || out.Items[0].Action != "check P Q" || out.Items[0].Size != "1200000" || out.Items[1].Errors != "" || out.Items[1].Speed != "850 MB/s" {
		t.Fatalf("history: %+v %v", out, err)
	}
	fixtureFile(t, path, "not a row")
	if _, err = n.ParityHistory(t.Context()); err == nil {
		t.Fatal("returned malformed history")
	}
	n.historyLog = filepath.Join(filepath.Dir(path), "unmounted", "parity-checks.log")
	if _, err = n.ParityHistory(t.Context()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("mistook missing directory for empty history: %v", err)
	}
}

// A parity slot that was never assigned appears as DISK_NP_DSBL and must not
// block starting a parity-less array.
func TestArrayStartsWithEmptyDisabledParity(t *testing.T) {
	dir := t.TempDir()
	n := NativeStorage{arrayINI: filepath.Join(dir, "var.ini"), disksINI: filepath.Join(dir, "disks.ini"), tool: mockTool(t)}
	fixtureFile(t, n.disksINI, readyDisk+"[parity]\ntype=Parity\nstatus=DISK_NP_DSBL\n")
	fixtureFile(t, n.arrayINI, "mdState=STOPPED\nfsState=Stopped\n"+strings.ReplaceAll(readyArray, "mdNumInvalid=0", "mdNumInvalid=1"))
	v, err := n.HostStorageVersion(t.Context(), "storage.array.start")
	if err != nil || v == "" {
		t.Fatal("empty disabled parity blocked start:", err)
	}
}
