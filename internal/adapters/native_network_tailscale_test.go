package adapters

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func testTailscaleManifest() []byte {
	pluginVersion := "2025.01.01.0001"
	utils := "unraid-tailscale-utils-" + pluginVersion + "-noarch-1.txz"
	archive := "tailscale_1.2.3_amd64.tgz"
	return []byte(fmt.Sprintf(`<PLUGIN name="tailscale" version="%s" pluginURL="%s">
<FILE Name="/boot/config/plugins/tailscale/%s"><URL>https://pkgs.tailscale.com/stable/%s</URL><SHA256>%s</SHA256></FILE>
<FILE Name="/boot/config/plugins/tailscale/%s"><URL>https://github.com/unraid/unraid-tailscale/releases/download/%s/%s</URL><SHA256>%s</SHA256></FILE></PLUGIN>`, pluginVersion, tailscalePluginURL, archive, archive, strings.Repeat("a", 64), utils, pluginVersion, utils, strings.Repeat("b", 64)))
}

func TestNativeNetworkTailscaleInstall(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := NativeNetwork{root: root}
	path := n.path("/approved/tailscale.plg")
	manifest := testTailscaleManifest()
	putServiceFixture(t, n, "/approved/tailscale.plg", string(manifest))
	n.approved, err = ApprovePlugins([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	r, err := parseTailscaleRelease(manifest)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	state := `{"Version":"1.2.3-t123","BackendState":"NeedsLogin","AuthURL":"redacted-test-marker"}`
	n.run = func(_ context.Context, tool string, args ...string) (string, error) {
		switch tool {
		case pluginTool:
			if len(args) != 2 || args[0] != "install" || filepath.Base(args[1]) != "tailscale.plg" || args[1] == path {
				t.Fatal("installer input was not staged")
			}
			actual, e := os.ReadFile(args[1])
			if e != nil || !bytes.Equal(actual, manifest) {
				t.Fatal("incorrect manifest")
			}
			calls++
			putServiceFixture(t, n, installed+"/tailscale.plg", string(actual))
			if err := os.MkdirAll(n.path(registered), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(n.path(installed+"/tailscale.plg"), n.path(registered+"/tailscale.plg")); err != nil {
				t.Fatal(err)
			}
			pkg := "unraid-tailscale-utils-" + r.version + "-noarch-1"
			putServiceFixture(t, n, "/var/log/packages/"+pkg, "PACKAGE NAME:  "+pkg+"\n")
			return "", nil
		case tailscaleCLI:
			if !slices.Equal(args, []string{"status", "--json", "--peers=false"}) {
				t.Fatal("unexpected daemon request")
			}
			return state, nil
		default:
			t.Fatal("unexpected command", tool)
			return "", errTarget
		}
	}
	ctx := WithGrant(t.Context(), tailscaleInstall, []string{"host"})
	if v, err := n.TailscaleVersion(ctx); err != nil || !strings.HasPrefix(v, "absent:") {
		t.Fatal("preflight", v, err)
	}
	if _, err := n.InstallTailscale(WithGrant(t.Context(), "software.plugin.install", []string{"plugin:tailscale"})); err == nil || calls != 0 {
		t.Fatal("wrong action grant")
	}
	for _, name := range []string{"tailscale-preview.plg", "tailscale-trunk.plg", "tailscale.plg"} {
		putServiceFixture(t, n, installed+"/"+name, "different")
		if _, err := n.InstallTailscale(ctx); !errors.Is(err, ErrNotApplied) || calls != 0 {
			t.Fatal("conflicting manifest not blocked", name, err)
		}
		if err := os.Remove(n.path(installed + "/" + name)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := n.InstallTailscale(ctx)
	if err != nil || calls != 1 || !strings.HasSuffix(got.Ref, ":1.2.3:NeedsLogin") || strings.Contains(got.Ref, "redacted-test-marker") {
		t.Fatal("receipt", got, err, calls)
	}
	if v, err := n.TailscaleVersion(ctx); err != nil || !strings.HasPrefix(v, "registered:") {
		t.Fatal("registration version", v, err)
	}
	if _, err := n.InstallTailscale(ctx); err != nil || calls != 1 {
		t.Fatal("reinstalled", err)
	}
	state = `{"Version":"1.2.4-other","BackendState":"Running"}`
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := n.InstallTailscale(short); !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
		t.Fatal("accepted wrong daemon generation", err)
	}
	putServiceFixture(t, n, "/approved/tailscale.plg", string(manifest)+" ")
	if _, err := n.InstallTailscale(ctx); !errors.Is(err, ErrNotApplied) || calls != 1 {
		t.Fatal("changed local approval accepted", err)
	}
}

func TestNativeNetworkTailscaleSourceAndDigests(t *testing.T) {
	b := testTailscaleManifest()
	for _, replace := range [][2]string{
		{tailscalePluginURL, "https://example.invalid/tailscale.plg"},
		{"https://pkgs.tailscale.com/stable/", "https://example.invalid/"},
		{strings.Repeat("a", 64), "invalid"},
		{"/boot/config/plugins/tailscale/tailscale_", "/tmp/tailscale_"},
	} {
		if _, err := parseTailscaleRelease(bytes.ReplaceAll(b, []byte(replace[0]), []byte(replace[1]))); err == nil {
			t.Fatal("accepted mismatched source or digest")
		}
	}
}
