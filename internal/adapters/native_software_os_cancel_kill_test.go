package adapters

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func TestOSCancelDeathAndRecovery(t *testing.T) {
	const from, to = "7.4.1", "7.4.2"
	run := hash("killed-cancel")
	ctx := WithGrant(t.Context(), catalog.OSCancel, []string{"host"})
	if mode := os.Getenv("UNRAID_TEST_CANCEL_MODE"); mode != "" {
		n := NativeSoftware{Root: os.Getenv("UNRAID_TEST_CANCEL_ROOT")}
		n.Tool = cancelFixtureTool(n, t)
		gen := os.Getenv("UNRAID_TEST_CANCEL_GEN")
		at, _ := strconv.Atoi(os.Getenv("UNRAID_TEST_CANCEL_STOP"))
		if mode == "interrupt" {
			_, err := n.cancelOSRun(ctx, from, to, gen, n.path("/state"), run, func(i int) {
				if i == at {
					if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
						t.Fatal(err)
					}
				}
			})
			t.Fatal("did not interrupt cancellation", err)
		}
		ref, err := n.RecoverOSCancel(ctx, n.path("/state"), run)
		switch mode {
		case "rolled_back", "preparing":
			if !errors.Is(err, ErrNotApplied) || ref.Ref != "" {
				t.Fatal("unproven rollback", ref, err)
			}
			after, e := n.OSCancelVersion(ctx, from, to)
			if e != nil || after != gen {
				t.Fatal("restored state differs from preflight", e)
			}
		case "committed":
			if err != nil || ref.Ref != "os-cancel:"+gen {
				t.Fatal("unproven committed state", ref, err)
			}
			files, e := os.ReadDir(n.path("/boot/previous"))
			if e != nil || len(files) != 0 {
				t.Fatal("obsolete files remain", e)
			}
		case "other_boot", "foreign_file":
			if err == nil || errors.Is(err, ErrNotApplied) || ref.Ref != "" {
				t.Fatal("uncertain state claimed as terminal", ref, err)
			}
		default:
			t.Fatal("unknown child mode")
		}
		return
	}
	for _, tc := range []struct {
		mode string
		stop int
	}{{"preparing", -2}, {"rolled_back", 3}, {"committed", -1}, {"other_boot", 3}, {"foreign_file", 3}} {
		t.Run(tc.mode, func(t *testing.T) {
			n := cancelFixture(t)
			gen, err := n.OSCancelVersion(ctx, from, to)
			if err != nil {
				t.Fatal(err)
			}
			launch := func(mode string) ([]byte, error) {
				cmd := exec.Command(os.Args[0], "-test.run=^TestOSCancelDeathAndRecovery$", "-test.count=1")
				cmd.Env = append(os.Environ(), "UNRAID_TEST_CANCEL_MODE="+mode, "UNRAID_TEST_CANCEL_ROOT="+n.Root, "UNRAID_TEST_CANCEL_GEN="+gen, "UNRAID_TEST_CANCEL_STOP="+strconv.Itoa(tc.stop))
				return cmd.CombinedOutput()
			}
			output, e := launch("interrupt")
			var exit *exec.ExitError
			if !errors.As(e, &exit) || exit.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("child did not die at selected step: %v %s", e, output)
			}
			if tc.stop > 0 {
				first, e := os.ReadFile(n.path("/boot/bzfirmware"))
				if e != nil || string(first) != "bzfirmware-"+from {
					t.Fatal("first boot file not exchanged")
				}
				later, e := os.ReadFile(n.path("/boot/bzroot"))
				if e != nil || string(later) != "bzroot-"+to {
					t.Fatal("test did not stop midway")
				}
			}
			switch tc.mode {
			case "other_boot":
				osFixtureWrite(t, n.path("/proc/sys/kernel/random/boot_id"), osNextBoot)
			case "foreign_file":
				osFixtureWrite(t, n.path("/boot/bzimage"), "concurrent operator change")
			}
			for range 2 {
				if b, e := launch(tc.mode); e != nil {
					t.Fatalf("new process recovery failed: %v %s", e, b)
				}
			}
			if tc.mode == "foreign_file" {
				b, e := os.ReadFile(n.path("/boot/bzimage"))
				if e != nil || string(b) != "concurrent operator change" {
					t.Fatal("recovery overwrote a changed file")
				}
			}
			if tc.mode == "rolled_back" {
				if _, e := n.CancelOS(ctx, from, to, gen, n.path("/state"), hash("another-cancel")); !errors.Is(e, ErrNotApplied) {
					t.Fatal("accepted a new cancel while the prior WAL awaits receipt persistence", e)
				}
			}
		})
	}
}
