package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestNextbootManagerStaging(t *testing.T) {
	n := softwareFixture(t)
	id := "demo"
	const source = "https://example.org/demo.plg"
	// Use numeric versions for which ordinary lexical ordering is wrong.
	old := testPLG(id, "2", source)
	want := testPLG(id, "10", source)
	p := n.path("/approved/demo.plg")
	osFixtureWrite(t, p, want)
	var err error
	n.Approved, err = ApprovePlugins([]string{p})
	if err != nil {
		t.Fatal(err)
	}
	seedRegistration(t, n, id+".plg", old)
	osFixtureWrite(t, n.path("/tmp/plugins/demo.plg"), want)
	osFixtureWrite(t, n.path("/etc/unraid-version"), "version=\"7.4.1\"\n")
	queue := n.path(nextbootDir)
	osFixtureWrite(t, filepath.Join(queue, "sibling", "data"), "unchanged")
	osFixtureWrite(t, filepath.Join(queue, "sibling.plg"), testPLG("sibling", "2", "https://example.org/sibling.plg"))
	payload := map[string]nextbootPayloadFile{"demo/sub/data": {SHA256: hash("approved")}}
	var modes []string
	n.Tool = func(_ context.Context, cmd string, args ...string) (string, error) {
		switch cmd {
		case osPHP:
			if len(args) != 10 || args[1] != nextbootLayoutPHP || args[4] != id || args[5] != "10" || args[6] != "7.4.2" || args[7] != "2" {
				t.Fatal("wrong native layout inputs", args)
			}
			b, e := os.ReadFile(args[3])
			if e != nil || string(b) != want || args[3] == p {
				t.Fatal("layout bytes not pinned")
			}
			raw, _ := json.Marshal(payload)
			return string(raw), nil
		case "/usr/bin/unshare":
			modes = append(modes, cmd)
			if !slices.Equal(args[:8], []string{"--mount", "--propagation", "private", "--", "/bin/sh", "-c", nextbootRun, "unraid-nextboot"}) || args[9] != "demo.plg" || args[10] != "7.4.2" {
				t.Fatal("wrong native manager contract", args)
			}
			stage := args[8]
			for rel, content := range map[string]string{"cache/demo.plg": want, "config/plugins/demo.plg": old} {
				b, e := os.ReadFile(filepath.Join(stage, rel))
				if e != nil || string(b) != content {
					t.Fatal(rel, e)
				}
			}
			out := filepath.Join(stage, "config", "plugins-nextboot")
			osFixtureWrite(t, filepath.Join(out, "demo.plg"), want)
			osFixtureWrite(t, filepath.Join(out, "demo/sub/data"), "approved")
			return "", nil
		}
		t.Fatal("unexpected native command", cmd)
		return "", errTarget
	}
	ctx := WithGrant(t.Context(), nextbootAction, []string{"plugin:demo"})
	expected, e := n.PluginVersion(ctx, nextbootAction, "plugin:demo", "7.4.2")
	if e != nil {
		t.Fatal(e)
	}
	if _, err = n.StageNextboot(WithGrant(t.Context(), nextbootAction, []string{"plugin:sibling"}), id, "7.4.2", expected); err == nil || len(modes) != 0 {
		t.Fatal("sibling changed queue")
	}
	osFixtureWrite(t, filepath.Join(queue, "demo/sub/data"), "different")
	if _, err = n.StageNextboot(ctx, id, "7.4.2", expected); !errors.Is(err, ErrNotApplied) || len(modes) != 0 {
		t.Fatal("conflicting queued bytes accepted", err)
	}
	if err = os.Remove(filepath.Join(queue, "demo/sub/data")); err != nil {
		t.Fatal(err)
	}
	siblingDir := queue
	if runtime.GOOS != "linux" {
		// Linux exchange with a pre-existing queue is exercised on the guest.
		// Exercise the first no-replace publication on the development Mac.
		siblingDir = queue + "-saved"
		if err = os.Rename(queue, siblingDir); err != nil {
			t.Fatal(err)
		}
	}
	ref, err := n.StageNextboot(ctx, id, "7.4.2", expected)
	if err != nil || !strings.HasPrefix(ref.Ref, "nextboot:demo:10:") || len(modes) != 1 {
		t.Fatal(ref, err)
	}
	list, err := n.NextbootPlugins(ctx, id)
	if err != nil || !slices.Equal(list.Items, []NextbootPlugin{{id, "10", hash(want)}}) {
		t.Fatal(list, err)
	}
	for path, content := range map[string]string{n.path(installed + "/demo.plg"): old, filepath.Join(siblingDir, "sibling", "data"): "unchanged", filepath.Join(queue, "demo/sub/data"): "approved"} {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, []byte(content)) {
			t.Fatal(path, err)
		}
	}
	if err = os.Remove(filepath.Join(queue, "demo/sub/data")); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(filepath.Join(queue, "sibling", "data"), filepath.Join(queue, "demo/sub/data")); err != nil {
		t.Fatal(err)
	}
	if _, err = n.PluginVersion(ctx, nextbootAction, "plugin:demo", "7.4.2"); err == nil {
		t.Fatal("link accepted as dependency")
	}
}
