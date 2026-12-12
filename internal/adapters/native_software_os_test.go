package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const osOriginalBoot = "2863468a-55dd-474e-91d8-334b947b0ba4"
const osNextBoot = "c287c5d2-2a7b-4417-848e-9e8505afa220"

func osFixtureWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

func osFixtureRelease(t *testing.T, n NativeSoftware, dir, release string) {
	t.Helper()
	osFixtureWrite(t, n.path(dir+"/changes.txt"), "# Version "+release+" 2026-11-20\n")
	for _, name := range osBootImages {
		contents := name + "-" + release
		osFixtureWrite(t, n.path(dir+"/"+name), contents)
		osFixtureWrite(t, n.path(dir+"/"+name+".sha256"), hash(contents)+"\n")
	}
}

func osFixture(t *testing.T) NativeSoftware {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := NativeSoftware{Root: root}
	osFixtureWrite(t, n.path("/etc/unraid-version"), "version=\"7.4.2\"\n")
	osFixtureWrite(t, n.path("/proc/sys/kernel/random/boot_id"), osOriginalBoot+"\n")
	osFixtureWrite(t, n.path("/var/local/emhttp/var.ini"), "mdState=STOPPED\nfsState=Stopped\n")
	osFixtureRelease(t, n, "/boot", "7.4.2")
	osFixtureRelease(t, n, "/boot/previous", "7.4.1")
	osFixtureWrite(t, n.path(osCache), `<PLUGIN name="unRAIDServer" version="7.4.10"/>`)
	return n
}

func osFixtureTools(t *testing.T, n NativeSoftware, dispatch func(string, []string)) nativeTool {
	t.Helper()
	return func(_ context.Context, executable string, args ...string) (string, error) {
		switch {
		case executable == osManager && slices.Equal(args, []string{"name", n.path(osCache)}):
			return "unRAIDServer", nil
		case executable == osManager && slices.Equal(args, []string{"version", n.path(osCache)}):
			return "7.4.10", nil
		case executable == osPHP && slices.Equal(args, []string{"-r", osCompare, "--", "7.4.10", "7.4.2"}):
			return "1", nil
		case executable == osPHP && slices.Equal(args, []string{"-r", osCompare, "--", "7.4.1", "7.4.2"}):
			return "-1", nil
		}
		if dispatch == nil {
			t.Fatalf("unexpected native command %s %v", executable, args)
		}
		dispatch(executable, args)
		return "", nil
	}
}

func TestNativeOSUpdateCache(t *testing.T) {
	n := osFixture(t)
	n.Tool = osFixtureTools(t, n, nil)
	s, err := n.OSUpdate(t.Context())
	if err != nil || s.Values["installed"] != "7.4.2" || s.Values["cached_version"] != "7.4.10" || s.Values["status"] != "update available" {
		t.Fatal(s, err)
	}
	before, err := n.OSVersion(t.Context(), osApplyAction)
	if err != nil {
		t.Fatal(err)
	}
	osFixtureWrite(t, n.path(osCache), `<PLUGIN name="unRAIDServer" version="7.4.10" author="changed"/>`)
	after, err := n.OSVersion(t.Context(), osApplyAction)
	if err != nil || before == after {
		t.Fatal("cache contents not pinned", err)
	}
	if err := os.Chmod(n.path(osCache), 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := n.OSVersion(t.Context(), osApplyAction); err == nil {
		t.Fatal("accepted mutable cache")
	}
	if err := os.Remove(n.path(osCache)); err != nil {
		t.Fatal(err)
	}
	s, err = n.OSUpdate(t.Context())
	if err != nil || s.Values["status"] != "no cached update" {
		t.Fatal(s, err)
	}
}

func TestNativeOSStagingAndBootEvidence(t *testing.T) {
	for _, tc := range []struct{ action, target string }{
		{osApplyAction, "7.4.10"},
		{osRollbackAction, "7.4.1"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			n := osFixture(t)
			writes := 0
			n.Tool = osFixtureTools(t, n, func(executable string, args []string) {
				writes++
				if tc.action == osApplyAction {
					if executable != "/usr/bin/unshare" || len(args) != 9 || !slices.Equal(args[:8], []string{"--mount", "--propagation", "private", "--", "/bin/sh", "-c", applyOSRun, "unraid-os-update"}) {
						t.Fatal("wrong stock update invocation", executable)
					}
					// A stock cache writer can replace the public name. The
					// private input to the manager stays at the selected version.
					osFixtureWrite(t, n.path(osCache), "changed by a concurrent stock operation")
					frozen, err := os.ReadFile(args[8])
					if err != nil || string(frozen) != `<PLUGIN name="unRAIDServer" version="7.4.10"/>` {
						t.Fatal("stock update read a different PLG")
					}
				} else if executable != osPHP || !slices.Equal(args, []string{"-d", "short_open_tag=1", "-r", osDowngrade, "--", tc.target}) {
					t.Fatalf("wrong rollback argv: %s %v", executable, args)
				}
				osFixtureRelease(t, n, "/boot", tc.target)
			})
			if _, err := n.OSChange(WithGrant(t.Context(), tc.action, []string{"plugin:sample"}), tc.action, ""); err == nil || writes != 0 {
				t.Fatal("unauthorized OS staging")
			}
			gen, err := n.OSVersion(t.Context(), tc.action)
			if err != nil || gen == "" {
				t.Fatal("missing OS generation", err)
			}
			ctx := WithGrant(t.Context(), tc.action, []string{"host"})
			if _, e := n.OSIntent(ctx, tc.action, gen+"changed"); !errors.Is(e, ErrNotApplied) {
				t.Fatal("accepted unplanned OS intent")
			}
			intent, e := n.OSIntent(ctx, tc.action, gen)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = n.OSChange(ctx, tc.action, "wrong intent"); !errors.Is(e, ErrNotApplied) || writes != 0 {
				t.Fatal("unbound boot change", e)
			}
			ref, err := n.OSChange(ctx, tc.action, intent.Ref)
			if !errors.Is(err, ErrOSRebootPending) || ref.Ref != intent.Ref || writes != 1 {
				t.Fatal(ref, err, writes)
			}
			if _, err := n.OSChange(ctx, tc.action, intent.Ref); !errors.Is(err, ErrNotApplied) || writes != 1 {
				t.Fatal("repeated staging", err)
			}
			if ok, err := n.OSVerify(t.Context(), ref.Ref); ok || err != nil {
				t.Fatal("same boot confirmed", err)
			}
			osFixtureWrite(t, n.path("/proc/sys/kernel/random/boot_id"), osNextBoot)
			if ok, err := n.OSVerify(t.Context(), ref.Ref); ok || err == nil {
				t.Fatal("mismatched new release confirmed")
			}
			osFixtureWrite(t, n.path("/etc/unraid-version"), "version="+tc.target)
			if ok, err := n.OSVerify(t.Context(), ref.Ref); !ok || err != nil {
				t.Fatal("new boot not confirmed", err)
			}
		})
	}
}

func TestNativeOSRejectsUnverifiedBootChanges(t *testing.T) {
	n := osFixture(t)
	n.Tool = osFixtureTools(t, n, nil)
	ctx := WithGrant(t.Context(), osRollbackAction, []string{"host"})
	gen, e := n.OSVersion(ctx, osRollbackAction)
	if e != nil {
		t.Fatal(e)
	}
	intent, e := n.OSIntent(ctx, osRollbackAction, gen)
	if e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct{ name, path, body string }{
		{"unknown previous entry", "/boot/previous/config", "unrelated"},
		{"image digest mismatch", "/boot/previous/bzroot", "corrupt"},
		{"active array", "/var/local/emhttp/var.ini", "mdState=STARTED\nfsState=Started\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := n.path(tc.path)
			old, err := os.ReadFile(p)
			osFixtureWrite(t, p, tc.body)
			t.Cleanup(func() {
				if errors.Is(err, os.ErrNotExist) {
					_ = os.Remove(p)
				} else {
					osFixtureWrite(t, p, string(old))
				}
			})
			if _, err := n.OSVersion(ctx, osRollbackAction); err == nil {
				t.Fatal("preflight allowed unsafe rollback")
			}
			if _, err := n.OSChange(ctx, osRollbackAction, intent.Ref); !errors.Is(err, ErrNotApplied) {
				t.Fatal(err)
			}
		})
	}
	n.Tool = osFixtureTools(t, n, func(_ string, _ []string) {})
	if ref, err := n.OSChange(ctx, osRollbackAction, intent.Ref); ref.Ref != "" || err == nil || errors.Is(err, ErrOSRebootPending) || errors.Is(err, ErrNotApplied) {
		t.Fatal("native exit without confirmed staging", ref, err)
	}
}
