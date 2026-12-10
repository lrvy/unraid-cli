package sim

import (
	"os/exec"
	"testing"
)

func TestShimRecordsCallsAndExit(t *testing.T) {
	dir := t.TempDir()
	shim := WriteShim(t, dir, "mdcmd", "exit 0")
	if out, err := exec.Command(shim, "status", "disk").CombinedOutput(); err != nil {
		t.Fatalf("shim failed: %v (%s)", err, out)
	}
	got := Calls(dir, "mdcmd")
	if len(got) != 1 || got[0] != "status disk" {
		t.Fatalf("calls = %q, want [status disk]", got)
	}
	ResetCalls(dir, "mdcmd")
	if got := Calls(dir, "mdcmd"); got != nil {
		t.Fatalf("calls after reset = %q, want nil", got)
	}

	fail := WriteShim(t, dir, "virsh", "exit 7")
	err := exec.Command(fail, "list").Run()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 7 {
		t.Fatalf("exit error = %v, want code 7", err)
	}
	if got := Calls(dir, "virsh"); len(got) != 1 || got[0] != "list" {
		t.Fatalf("virsh calls = %q, want [list]", got)
	}
}
