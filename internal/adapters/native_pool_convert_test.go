package adapters

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const raid1ProfileOutput = "Data, RAID1: total=1073741824, used=4096\nMetadata, RAID1: total=268435456, used=4096"

func TestPoolConvertHasBoundMembersAndProfiles(t *testing.T) {
	f := newPoolFixture(t, "btrfs")
	ctx := WithGrant(t.Context(), poolConvertAction, []string{"pool:cache"})
	const profile = "raid1"
	failStatus := exec.Command("/bin/sh", "-c", "exit 1").Run()
	initial := "Data, single: total=1073741824, used=4096\nMetadata, DUP: total=268435456, used=4096"
	f.n.tool = func(ctx context.Context, p string, a ...string) (string, error) {
		if p == btrfsProgram && slices.Equal(a, []string{"filesystem", "df", "--raw", "/mnt/cache"}) {
			return initial, nil
		}
		if p == btrfsProgram && f.phase == "running" && slices.Equal(a, []string{"balance", "status", "/mnt/cache"}) {
			return "Balance on '/mnt/cache' is running\n1 out of about 5 chunks balanced", failStatus
		}
		return f.tool(ctx, p, a...)
	}
	if _, e := f.n.PoolVersion(ctx, poolConvertAction, "", "cache", profile); e == nil {
		t.Fatal("accepted single-device conversion")
	}
	f.second = true
	f.saveDisks()
	for _, bad := range []string{"raid5", "raid10", "--full-balance", ""} {
		if _, e := f.n.PoolVersion(ctx, poolConvertAction, "", "cache", bad); e == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	v, e := f.n.PoolVersion(ctx, poolConvertAction, "", "cache", profile)
	if e != nil {
		t.Fatal(e)
	}
	run := strings.Repeat("e", 64)
	old := initial
	initial = raid1ProfileOutput
	if status, _, e := f.n.ChangePool(ctx, poolConvertAction, "", "cache", profile, f.root, run, v); status != "failed" || !errors.Is(e, ErrNotApplied) || len(f.writes) > 0 {
		t.Fatal("stale layout dispatched", status, e)
	}
	initial = old
	status, ref, e := f.n.ChangePool(ctx, poolConvertAction, "", "cache", profile, f.root, run, v)
	want := []string{btrfsProgram, "balance", "start", "-dconvert=raid1,soft", "-mconvert=raid1,soft", "/mnt/cache"}
	if e != nil || status != "running" || ref.Ref != run || len(f.writes) != 1 || !slices.Equal(f.writes[0], want) {
		t.Fatalf("conversion %s %v %v", status, e, f.writes)
	}
	dir, _ := poolTaskDir(f.root, run)
	fixtureFile(t, filepath.Join(dir, "exit"), "0")
	fixtureFile(t, filepath.Join(dir, "terminal"), "balance-output")
	fixtureFile(t, filepath.Join(dir, "balance-output"), "Done, had to relocate 1 out of 2 chunks")
	f.phase = "idle"
	for _, tc := range []struct{ text, state string }{
		{"", "unknown"}, {raid1ProfileOutput + "\nData, single: total=123456, used=0", "failed"}, {raid1ProfileOutput, "succeeded"},
	} {
		fixtureFile(t, filepath.Join(dir, "profiles"), tc.text)
		status, ref, e = f.n.ObservePool(ctx, f.root, run)
		if e != nil || status != tc.state || ref.Ref != run {
			t.Fatalf("terminal %q: %s %v", tc.text, status, e)
		}
	}
}
