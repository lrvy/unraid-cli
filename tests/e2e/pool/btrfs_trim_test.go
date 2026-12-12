//go:build linux && amd64 && integration

package pool_test

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func testPoolFITRIM(t *testing.T, c poolClient, state string) {
	t.Helper()
	requireBtrfsFixture(t)
	fsys := poolFilesystem(t)
	if fsys.members != [2]string{"/dev/vda", "/dev/vdb"} {
		t.Fatalf("unexpected FITRIM targets: %v", fsys.members)
	}
	runNativeFITRIM(t, c, state, "btrfs", fsys.fsid, fsys.members[:])
	if now := poolFilesystem(t); now != fsys {
		t.Fatalf("FITRIM changed Btrfs identity or membership: %+v -> %+v", fsys, now)
	}
}

func runNativeFITRIM(t *testing.T, c poolClient, state, filesystem, fsid string, members []string) {
	t.Helper()
	verifyPoolPayload(t)
	out, _ := poolCommand(t, c.env, 0, "/bin/findmnt", "-n", "-o", "OPTIONS", "--mountpoint", testPoolMount)
	for _, opt := range strings.Split(strings.TrimSpace(string(out)), ",") {
		if opt == "discard" || strings.HasPrefix(opt, "discard=") {
			t.Fatalf("background discard is enabled at %s: %s", testPoolMount, out)
		}
	}
	const action = "storage.trim.run"
	input := map[string]any{"target": testPoolName}

	// Create and free allocated blocks even if a previous filesystem setup
	// already discarded the initially blank devices. Keep the payload intact.
	spare, err := os.CreateTemp(testPoolMount, "trim-extent-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(spare.Name())
	if _, err = io.CopyN(spare, rand.Reader, 16<<20); err != nil {
		spare.Close()
		t.Fatal(err)
	}
	if err = spare.Sync(); err != nil {
		spare.Close()
		t.Fatal(err)
	}
	if err = spare.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(spare.Name()); err != nil {
		t.Fatal(err)
	}
	syscall.Sync()

	before := map[string]trimDiskStat{}
	for _, dev := range members {
		before[dev] = trimCounters(t, dev)
	}
	targets := []string{"pool:" + testPoolName}
	start := cancelReceipt(t, c.call(t, action, input, true), action, targets)
	dir := filepath.Join(state, "native-tasks", "pool", start.ID)
	t.Cleanup(func() {
		if t.Failed() {
			native, _ := os.ReadFile(filepath.Join(dir, "output"))
			t.Logf("fstrim output for run %s: %q", start.ID, native)
		}
	})
	if start.Status != "running" && start.Status != "unknown" && start.Status != "succeeded" {
		t.Fatalf("FITRIM launch: %+v", start)
	}
	done := lookupPoolRun(t, c, start, "succeeded")
	var task struct {
		Run, FS, Pool, Mount, Program string
		Args                          []string
	}
	if err := json.Unmarshal([]byte(trimRead(t, filepath.Join(dir, "trim.json"))), &task); err != nil {
		t.Fatal(err)
	}
	if task.Run != done.ID || task.FS != filesystem || task.Pool != testPoolName || task.Mount != testPoolMount ||
		task.Program != "/sbin/fstrim" || !slices.Equal(task.Args, []string{"-v", testPoolMount}) {
		t.Fatalf("unexpected native trim job: %+v", task)
	}
	native := trimRead(t, filepath.Join(dir, "output"))
	// Compare the exact byte count reported for this mount, not its rounded human-readable size.
	m := regexp.MustCompile("^" + regexp.QuoteMeta(testPoolMount) + `: [^()\n]+ \(([0-9]+) bytes?\) trimmed$`).FindStringSubmatch(native)
	if len(m) != 2 {
		t.Fatalf("unexpected output from the guest fstrim: %q", native)
	}
	n, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil || n == 0 {
		t.Fatalf("expected positive native bytes trimmed, got %q", m[1])
	}
	ev := done.Results[0].Evidence
	if ev.Ref != done.ID || ev.Values["exit_code"] != "0" || ev.Values["filesystem"] != filesystem ||
		ev.Values["pool"] != testPoolName || ev.Values["bytes_trimmed"] != m[1] || trimRead(t, filepath.Join(dir, "exit")) != "0" {
		t.Fatalf("receipt differs from native FITRIM output %q: %+v", native, done)
	}
	discarded := false
	for _, dev := range members {
		prev, after := before[dev], trimCounters(t, dev)
		if after.requests < prev.requests || after.sectors < prev.sectors {
			t.Fatalf("discard counters reset for %s: %+v -> %+v", dev, prev, after)
		}
		reqs, sectors := after.requests-prev.requests, after.sectors-prev.sectors
		if (reqs == 0) != (sectors == 0) {
			t.Fatalf("inconsistent completed discards for %s: requests=%d sectors=%d", dev, reqs, sectors)
		}
		if reqs > 0 {
			discarded = true
		}
		t.Logf("%s FITRIM delta: requests=%d sectors=%d", dev, reqs, sectors)
	}
	if !discarded {
		t.Fatal("FITRIM returned positive bytes without any completed discard on its member disks")
	}
	again := lookupPoolRun(t, c, start, "succeeded")
	var stored poolJobReceipt
	filename := fmt.Sprintf("%x.json", sha256.Sum256([]byte(done.ID)))
	if err := json.Unmarshal([]byte(trimRead(t, filepath.Join(state, "runs", filename))), &stored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored, done) {
		t.Fatalf("persisted run differs from CLI lookup: %+v", stored)
	}
	if !reflect.DeepEqual(again, done) {
		t.Fatalf("durable lookup changed the FITRIM receipt: %+v -> %+v", done, again)
	}
	verifyPoolPayload(t)
	t.Logf("FITRIM run=%s request=%s fsid=%s bytes_trimmed=%d filesystem=%s", done.ID, done.RequestID, fsid, n, filesystem)
}
