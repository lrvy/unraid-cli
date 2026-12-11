package runs

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestDispatchLeaseSurvivesReceiptReplacementAndReleasesOnCrash(t *testing.T) {
	const helper = "UNRAID_CLI_TEST_LEASE_DIR"
	const id = "sample"
	if dir := os.Getenv(helper); dir != "" {
		s := Store{Dir: dir}
		lease, err := s.TryLease(id)
		if err != nil || lease == nil {
			t.Fatal("worker could not claim")
		}
		defer lease.Close()
		r := Run{ID: id, Status: "pending"}
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
		r.Status = "running"
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
		fmt.Println("ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}

	s := Store{Dir: t.TempDir()}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDispatchLeaseSurvivesReceiptReplacementAndReleasesOnCrash$")
	child.Env = append(os.Environ(), helper+"="+s.Dir)
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "ready\n" {
		t.Fatalf("worker did not acquire lease: %v", err)
	}
	if f, err := s.TryLease(id); err != nil || f != nil {
		t.Fatal("worker lost lock when receipt was replaced")
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err == nil {
		t.Fatal("expected worker crash")
	}
	f, err := s.TryLease(id)
	if err != nil || f == nil {
		t.Fatal("dead worker still holds lease")
	}
	defer f.Close()
	r, err := s.Get(id)
	if err != nil || r.Status != "running" {
		t.Fatal("durable receipt lost on crash")
	}
}
