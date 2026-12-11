//go:build linux && amd64

package adapters

import (
	"os/exec"
	"testing"
	"time"
)

func TestShareJobPinnedLinuxProcess(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	proc, err := openShareJobProcess(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	defer proc.close()
	if exited, err := proc.exited(); err != nil || exited {
		t.Fatalf("missing live process: %v", err)
	}
	if err := proc.terminate(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
		if err == nil {
			t.Fatal("expected terminated process")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("process did not exit")
	}
	if exited, err := proc.exited(); err != nil || !exited {
		t.Fatalf("missing exit: %v", err)
	}
}
