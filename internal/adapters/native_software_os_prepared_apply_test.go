package adapters

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func preparedArchiveFixture(t *testing.T, version string) []byte {
	t.Helper()
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	add := func(name, data string) {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	add("changes.txt", "# Version "+version+"\n")
	for _, name := range osBootImages {
		content := name + "-" + version
		add(name, content)
		add(name+".sha256", hash(content)+"\n")
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestNativeSelectedOSInstall(t *testing.T) {
	for _, scenario := range []string{"upgrade", "downgrade", "wrong archive", "different staged images", "expired registration", "unrelated healthy registration", "plan changed receipt", "plan changed plugin", "unsupported release", "selected equal", "missing publisher proof", "other target grant", "rollback with selector"} {
		t.Run(scenario, func(t *testing.T) {
			installed, target := "7.4.10", "7.4.1"
			switch scenario {
			case "upgrade":
				installed, target = "7.4.1", "7.4.10"
			case "unsupported release":
				target = "7.4.0"
			case "selected equal":
				target = installed
			}
			n := osGUIReportFixture(t, installed)
			osPublisherTestIdentity(t, n)
			if err := os.MkdirAll(n.path("/run"), 0755); err != nil {
				t.Fatal(err)
			}
			manifest := `<PLUGIN name="unRAIDServer" version="` + target + `"/>`
			osFixtureWrite(t, n.path(osCache), manifest)
			payload := preparedArchiveFixture(t, target)
			osFixtureWrite(t, n.path("/tmp/unRAIDServer.zip"), string(payload))
			selected := PreparedOSRelease{osOriginalBoot, target, hash(string(payload)), hash(manifest)}
			ident, err := n.osPublisherIdentity()
			if err != nil {
				t.Fatal(err)
			}
			if validPublisherVersion(target) && scenario != "missing publisher proof" {
				if err := n.rememberPublisherRelease(ident, target, selected.ReleaseSHA256, selected.PluginSHA256); err != nil {
					t.Fatal(err)
				}
			}
			ctx := WithGrant(t.Context(), osApplyAction, []string{"host"})
			if scenario == "other target grant" {
				ctx = WithGrant(t.Context(), osApplyAction, []string{"plugin:other"})
			}
			action := osApplyAction
			if scenario == "rollback with selector" {
				action = osRollbackAction
			}
			dispatches := 0
			tools := n.Tool
			n.Tool = func(ctx context.Context, exe string, args ...string) (string, error) {
				if exe == osManager && slices.Equal(args, []string{"version", n.path(osCache)}) {
					return target, nil
				}
				if exe != "/usr/bin/unshare" {
					return tools(ctx, exe, args...)
				}
				dispatches++
				if len(args) != 10 || !slices.Equal(args[:8], []string{"--mount", "--propagation", "private", "--", "/bin/sh", "-c", installPreparedOSRun, "unraid-os-install"}) ||
					!strings.Contains(args[6], "plugin install /tmp/plugins/unRAIDServer.plg forced") {
					t.Fatal("wrong selective stock manager invocation")
				}
				dir := args[8]
				// Simulate a stock check racing the installation. The script
				// receives the prepared XML and archive via private mount inputs.
				osFixtureWrite(t, n.path(osCache), "different cached release")
				osFixtureWrite(t, n.path("/tmp/unRAIDServer.zip"), "concurrent replacement")
				plg, err := os.ReadFile(filepath.Join(dir, "unRAIDServer.plg"))
				if err != nil || string(plg) != manifest {
					t.Fatal("unbound manifest")
				}
				got, err := os.ReadFile(filepath.Join(dir, "selected.zip"))
				if err != nil || !bytes.Equal(got, payload) {
					t.Fatal("unbound archive")
				}
				osFixtureRelease(t, n, "/boot", target)
				if scenario == "different staged images" {
					osFixtureWrite(t, n.path("/boot/bzimage"), "different bytes")
					osFixtureWrite(t, n.path("/boot/bzimage.sha256"), hash("different bytes"))
				}
				return "", nil
			}
			if scenario == "downgrade" {
				if _, err := n.OSVersion(ctx, osApplyAction); err == nil {
					t.Fatal("legacy cache-only plan accepted a downgrade")
				}
			}
			gen, err := n.OSVersion(ctx, action, selected)
			switch scenario {
			case "unsupported release", "selected equal", "missing publisher proof", "other target grant", "rollback with selector":
				if err == nil || dispatches != 0 {
					t.Fatal("accepted invalid selected release", scenario)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "plan changed receipt" {
				selected.RequestID = osNextBoot
			}
			intent, err := n.OSIntent(ctx, action, gen, selected)
			if scenario == "plan changed receipt" {
				if !errors.Is(err, ErrNotApplied) || dispatches != 0 {
					t.Fatal("changed receipt accepted", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "expired registration":
				p := n.path("/var/local/emhttp/var.ini")
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				osFixtureWrite(t, p, string(b)+"\nregExp=1\n")
			case "unrelated healthy registration":
				osFixtureWrite(t, n.path("/boot/config/Pro.key"), "new synthetic bytes")
			case "plan changed plugin":
				osFixtureWrite(t, n.path(osCache), manifest+"\n")
			case "wrong archive":
				osFixtureWrite(t, n.path("/tmp/unRAIDServer.zip"), "invalid archive")
			}
			ref, err := n.OSChange(ctx, action, intent.Ref, selected)
			switch scenario {
			case "expired registration", "unrelated healthy registration", "plan changed plugin", "wrong archive":
				if !errors.Is(err, ErrNotApplied) || dispatches != 0 || ref.Ref != "" {
					t.Fatal("dispatched changed/unauthorized inputs", err)
				}
			case "different staged images":
				if err == nil || errors.Is(err, ErrOSRebootPending) || ref.Ref != "" || dispatches != 1 {
					t.Fatal("accepted different self-consistent images", err)
				}
			default:
				if !errors.Is(err, ErrOSRebootPending) || ref.Ref != StagedOSReference(intent.Ref) || ref.Ref == intent.Ref || dispatches != 1 {
					t.Fatal("missing staged receipt", err)
				}
				if yes, err := n.OSVerify(ctx, ref.Ref); yes || err != nil {
					t.Fatal("confirmed on the same boot")
				}
				osFixtureWrite(t, n.path("/proc/sys/kernel/random/boot_id"), osNextBoot)
				osFixtureWrite(t, n.path("/etc/unraid-version"), "version="+target)
				if yes, err := n.OSVerify(ctx, ref.Ref); !yes || err != nil {
					t.Fatal("new boot did not confirm verified staged release", err)
				}
				if yes, err := n.OSVerify(ctx, intent.Ref); yes || err != nil {
					t.Fatal("unverified dispatch intent succeeded after reboot", err)
				}
			}
		})
	}
}
