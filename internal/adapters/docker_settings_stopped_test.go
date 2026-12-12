package adapters

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestDockerStoppedSettingsPreserveMetadata(t *testing.T) {
	// Short canonical socket path also exercises the actual ENOENT result
	// from a stopped daemon on platforms with short sockaddr_un limits.
	dir, err := os.MkdirTemp("/tmp", "docker-cfg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(root, "docker.sock")
	d := NewDocker(socket)
	cfg := d.localPath(dockerSettings)
	varFile := d.localPath("/var/local/emhttp/var.ini")
	const original = "# keep this comment\nDOCKER_ENABLED=\"yes\"\nDOCKER_TIMEOUT=\"10\"\nUNRELATED=\"keep\"\n"
	const stopped = "fsState=\"Stopped\"\nmdState=\"STOPPED\"\n"
	for path, contents := range map[string]string{cfg: original, varFile: stopped} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(cfg, 65534, 65534); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(cfg, 0644); err != nil {
		t.Fatal(err)
	}
	originalInfo, err := os.Stat(cfg)
	if err != nil {
		t.Fatal(err)
	}
	originalOwner := originalInfo.Sys().(*syscall.Stat_t)
	expect := original
	verifyConfig := func() {
		t.Helper()
		info, err := os.Lstat(cfg)
		if err != nil {
			t.Fatal(err)
		}
		owner := info.Sys().(*syscall.Stat_t)
		if info.Mode() != originalInfo.Mode() || owner.Uid != originalOwner.Uid || owner.Gid != originalOwner.Gid {
			t.Fatalf("docker.cfg metadata changed: mode=%v uid=%d gid=%d", info.Mode(), owner.Uid, owner.Gid)
		}
		b, err := os.ReadFile(cfg)
		if err != nil || string(b) != expect {
			t.Fatalf("docker.cfg differs from expected lines: %q, %v", b, err)
		}
		if b, err := os.ReadFile(varFile); err != nil || string(b) != stopped {
			t.Fatalf("array state file changed: %q, %v", b, err)
		}
		if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected the fixture Docker socket to remain absent, got %v", err)
		}
	}
	applies := 0
	d.run = func(_ context.Context, path string, args ...string) (string, error) {
		applies++
		if path != "/usr/local/sbin/emcmd" || !slices.Equal(args, []string{"cmdStatus=Apply"}) {
			t.Fatalf("unexpected settings invocation: %s %v", path, args)
		}
		verifyConfig()
		return "", nil
	}
	ctx := t.Context()
	wrong := WithGrant(ctx, "docker.settings.update", []string{"other"})
	if _, err := d.UpdateSettings(wrong, map[string]string{"DOCKER_TIMEOUT": "27"}); !errors.Is(err, ErrNotApplied) || applies != 0 {
		t.Fatalf("ungranted settings update: err=%v applies=%d", err, applies)
	}
	verifyConfig()
	grant := WithGrant(ctx, "docker.settings.update", []string{"host"})
	for i, timeout := range []string{"27", "10"} {
		expect = strings.Replace(original, `DOCKER_TIMEOUT="10"`, `DOCKER_TIMEOUT="`+timeout+`"`, 1)
		actual, err := d.UpdateSettings(grant, map[string]string{"DOCKER_TIMEOUT": timeout})
		if err != nil {
			t.Fatal(err)
		}
		verifyConfig()
		expectedRef := fmt.Sprintf("%x", sha256.Sum256([]byte(expect+":no")))
		if actual.Ref != expectedRef || applies != i+1 {
			t.Fatalf("wrong stopped-state evidence or apply count: ref=%q applies=%d", actual.Ref, applies)
		}
	}
}
