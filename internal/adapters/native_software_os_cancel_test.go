package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

func cancelFixture(t *testing.T) NativeSoftware {
	t.Helper()
	n := osFixture(t)
	if err := os.Mkdir(n.path("/state"), 0700); err != nil {
		t.Fatal(err)
	}
	osFixtureWrite(t, n.path("/etc/unraid-version"), "version=7.4.1\n")
	osFixtureWrite(t, n.path(cancelFlashPLG), `<PLUGIN name="unRAIDServer" version="7.4.2"/>`)
	osFixtureWrite(t, n.path(guiReleasePLG), `<PLUGIN name="unRAIDServer" version="7.4.1"/>`)
	osFixtureWrite(t, n.path(cancelReadme), "**REBOOT REQUIRED!**\n")
	osFixtureWrite(t, n.path(guiReleaseCache), `{"version":"7.4.2"}`)
	osFixtureWrite(t, n.path("/boot/previous/hardware"), "test hardware")
	osFixtureWrite(t, n.path("/boot/previous/license.txt"), "prior license")
	osFixtureWrite(t, n.path("/boot/license.txt"), "updated license")
	osFixtureWrite(t, n.path("/boot/config/plugins/neighbor.plg"), "unrelated plugin")
	osFixtureWrite(t, n.path("/var/log/plugins/neighbor.plg"), "unrelated registration")
	if err := os.Symlink(n.path(cancelFlashPLG), n.path(cancelLivePLG)); err != nil {
		t.Fatal(err)
	}
	n.Tool = cancelFixtureTool(n, t)
	return n
}

func cancelFixtureTool(n NativeSoftware, t *testing.T) nativeTool {
	return func(_ context.Context, path string, args ...string) (string, error) {
		switch {
		case path == osPHP && slices.Equal(args, []string{"-r", osCompare, "--", "7.4.2", "7.4.1"}):
			return "1", nil
		case path == "/sbin/mount" && len(args) == 0:
			release, e := n.osChanges("/boot")
			if release == "7.4.2" {
				return "/boot/previous/bzmodules on /usr type squashfs (ro,relatime)", e
			}
			return "/boot/bzmodules on /usr type squashfs (ro,relatime)", e
		default:
			t.Fatalf("unexpected executable %q %v", path, args)
			return "", errTarget
		}
	}
}

func TestOSCancelRestoresPinnedRelease(t *testing.T) {
	n := cancelFixture(t)
	ctx := WithGrant(t.Context(), catalog.OSCancel, []string{"host"})
	gen, err := n.OSCancelVersion(ctx, "7.4.1", "7.4.2")
	if err != nil || len(gen) != 64 {
		t.Fatal(gen, err)
	}
	for _, bad := range []string{"", strings.Repeat("0", 64)} {
		if _, e := n.CancelOS(ctx, "7.4.1", "7.4.2", bad, n.path("/state"), hash("cancel-request")); !errors.Is(e, ErrNotApplied) {
			t.Fatal("unbound generation accepted", e)
		}
	}
	ref, err := n.CancelOS(ctx, "7.4.1", "7.4.2", gen, n.path("/state"), hash("cancel-request"))
	if err != nil || ref.Ref != "os-cancel:"+gen || ref.Values["boot_id"] != osOriginalBoot || !validPublisherSHA(ref.Values["restored_sha256"]) {
		t.Fatal(ref, err)
	}
	if got, e := n.osChanges("/boot"); e != nil || got != "7.4.1" {
		t.Fatal(got, e)
	}
	if entries, e := os.ReadDir(n.path("/boot/previous")); e != nil || len(entries) != 0 {
		t.Fatal(entries, e)
	}
	for _, p := range []string{cancelFlashPLG, guiReleaseCache} {
		if _, e := os.Lstat(n.path(p)); !errors.Is(e, os.ErrNotExist) {
			t.Fatal(p, e)
		}
	}
	for p, want := range map[string]string{"/boot/config/plugins/neighbor.plg": "unrelated plugin", "/var/log/plugins/neighbor.plg": "unrelated registration", "/boot/hardware": "test hardware", "/boot/license.txt": "prior license", cancelReadme: normalOSReadme} {
		b, e := os.ReadFile(n.path(p))
		if e != nil || string(b) != want {
			t.Fatal(p, e)
		}
	}
	if actual, e := os.Readlink(n.path(cancelLivePLG)); e != nil || actual != n.path(guiReleasePLG) {
		t.Fatal(actual, e)
	}
	if _, e := n.OSCancelVersion(ctx, "7.4.1", "7.4.2"); !errors.Is(e, ErrNotApplied) {
		t.Fatal("accepted after cancellation", e)
	}
}

func TestOSCancelRejectsUnsafeTransition(t *testing.T) {
	for _, reason := range []string{"queue", "queue symlink", "unknown previous file", "release symlink", "boot sidecar", "changed staged version", "unchanged mount", "unrelated mount", "registration", "readme symlink", "dangling report dir", "boot grant", "target grant", "restored image changed"} {
		t.Run(reason, func(t *testing.T) {
			n := cancelFixture(t)
			ctx := WithGrant(t.Context(), catalog.OSCancel, []string{"host"})
			gen, err := n.OSCancelVersion(ctx, "7.4.1", "7.4.2")
			if err != nil {
				t.Fatal(err)
			}
			from, to := "7.4.1", "7.4.2"
			link := func(path, target string) {
				_ = os.Remove(n.path(path))
				if e := os.Symlink(n.path(target), n.path(path)); e != nil {
					t.Fatal(e)
				}
			}
			switch reason {
			case "queue":
				osFixtureWrite(t, n.path("/boot/config/plugins-nextboot/neighbor.plg"), "queued")
			case "queue symlink":
				link("/boot/config/plugins-nextboot", "/boot/config/plugins")
			case "unknown previous file":
				osFixtureWrite(t, n.path("/boot/previous/.private"), "untouched")
			case "release symlink":
				link("/boot/previous/hardware", "/boot/config/plugins/neighbor.plg")
			case "boot sidecar":
				osFixtureWrite(t, n.path("/boot/bzimage.sha256"), "wrong")
			case "changed staged version":
				to = "7.4.3"
			case "unchanged mount", "unrelated mount":
				original := n.Tool
				n.Tool = func(ctx context.Context, p string, a ...string) (string, error) {
					if p == "/sbin/mount" {
						return "/safe/boot/previous/bzmodules on /tmp/boot/previous/bzmodules type tmpfs (ro)", nil
					}
					return original(ctx, p, a...)
				}
			case "registration":
				link(cancelLivePLG, guiReleasePLG)
			case "readme symlink":
				link(cancelReadme, "/boot/config/plugins/neighbor.plg")
			case "dangling report dir":
				if e := os.RemoveAll(n.path("/tmp/unraidcheck")); e != nil {
					t.Fatal(e)
				}
				link("/tmp/unraidcheck", "/missing")
			case "boot grant":
				ctx = WithGrant(t.Context(), "software.os_update.apply", []string{"host"})
			case "target grant":
				ctx = WithGrant(t.Context(), catalog.OSCancel, []string{"plugin:sample"})
			case "restored image changed":
				osFixtureWrite(t, n.path("/boot/previous/hardware"), "different")
			}
			if _, e := n.CancelOS(ctx, from, to, gen, n.path("/state"), hash("cancel-request")); e == nil {
				t.Fatal("accepted unsafe cancel")
			}
			if got, e := os.ReadFile(n.path("/boot/config/plugins/neighbor.plg")); e != nil || string(got) != "unrelated plugin" {
				t.Fatal("changed neighbor", e)
			}
			if got, e := n.osChanges("/boot"); e != nil || got != "7.4.2" {
				t.Fatal("changed staged boot", got, e)
			}
			if reason == "queue" {
				b, e := os.ReadFile(n.path("/boot/config/plugins-nextboot/neighbor.plg"))
				if e != nil || string(b) != "queued" {
					t.Fatal("changed queue")
				}
			}
		})
	}
}

func TestOSCancelRollsBackFailedReadback(t *testing.T) {
	n := cancelFixture(t)
	ctx := WithGrant(t.Context(), catalog.OSCancel, []string{"host"})
	gen, e := n.OSCancelVersion(ctx, "7.4.1", "7.4.2")
	if e != nil {
		t.Fatal(e)
	}
	original := n.Tool
	n.Tool = func(ctx context.Context, p string, a ...string) (string, error) {
		if p == "/sbin/mount" {
			return "/boot/previous/bzmodules on /usr type squashfs (ro)", nil
		}
		return original(ctx, p, a...)
	}
	if _, e = n.CancelOS(ctx, "7.4.1", "7.4.2", gen, n.path("/state"), hash("cancel-request")); !errors.Is(e, ErrNotApplied) {
		t.Fatal("incomplete rollback", e)
	}
	n.Tool = original
	if again, e := n.OSCancelVersion(ctx, "7.4.1", "7.4.2"); e != nil || again != gen {
		t.Fatal("failed cancellation changed a planned input", again, e)
	}
	left, _ := filepath.Glob(n.path("/boot/config/plugins/.unraid-cli-cancel-*"))
	if len(left) != 0 {
		t.Fatal("unexpected private backup", left)
	}
}

func TestOSCancelKernelLoopEvidence(t *testing.T) {
	n := cancelFixture(t)
	const path = "/sys/class/block/loop17/loop/backing_file"
	osFixtureWrite(t, n.path(path), "/boot/previous/bzfirmware\n")
	n.Tool = func(_ context.Context, program string, args ...string) (string, error) {
		if program != "/sbin/mount" || len(args) != 0 {
			t.Fatal(program, args)
		}
		return "/usr/bzmodules on /usr type squashfs (ro)\n/dev/loop17 on /lib/firmware type squashfs (ro)\noverlay on /lib/firmware type overlay (rw)", nil
	}
	mounts, err := n.cancelMounts(t.Context(), "/boot/previous")
	if err != nil || mounts != "bzfirmware:loop17" {
		t.Fatal(mounts, err)
	}
	for _, bad := range []string{"/boot/previous/bzfirmware (deleted)", "/backup/boot/previous/bzfirmware", "/boot/previous/bzmodules", "/boot/bzfirmware"} {
		osFixtureWrite(t, n.path(path), bad)
		if _, err := n.cancelMounts(t.Context(), "/boot/previous"); err == nil {
			t.Fatalf("unexpected kernel backing file %q", bad)
		}
	}
	restored, e := n.cancelMounts(t.Context(), "/boot")
	if e != nil || restored != mounts {
		t.Fatal("boot backing path mismatch", restored, e)
	}
}

func TestOSCancelAuthenticatedDowngrade(t *testing.T) {
	n := cancelFixture(t)
	const from, to = "7.4.3", "7.4.1"
	osFixtureWrite(t, n.path("/etc/unraid-version"), "version="+from)
	osFixtureRelease(t, n, "/boot", to)
	osFixtureRelease(t, n, "/boot/previous", from)
	osFixtureWrite(t, n.path(cancelFlashPLG), `<PLUGIN name="unRAIDServer" version="7.4.1"/>`)
	osFixtureWrite(t, n.path(guiReleasePLG), `<PLUGIN name="unRAIDServer" version="7.4.3"/>`)
	n.Tool = func(_ context.Context, p string, a ...string) (string, error) {
		switch {
		case p == osPHP && slices.Equal(a, []string{"-r", osCompare, "--", to, from}):
			return "-1", nil
		case p == osPHP && slices.Equal(a, []string{"-r", osCompare, "--", to, "7.4.1"}):
			return "0", nil
		case p == "/sbin/mount" && len(a) == 0:
			ver, err := n.osChanges("/boot")
			if ver == to {
				return "/boot/previous/bzfirmware on /lib/firmware type squashfs (ro)", err
			}
			return "/boot/bzfirmware on /lib/firmware type squashfs (ro)", err
		default:
			t.Fatal(p, a)
			return "", errTarget
		}
	}
	ctx := WithGrant(t.Context(), catalog.OSCancel, []string{"host"})
	gen, e := n.OSCancelVersion(ctx, from, to)
	if e != nil {
		t.Fatal("staged official downgrade", e)
	}
	ref, e := n.CancelOS(ctx, from, to, gen, n.path("/state"), hash("cancel-request"))
	if e != nil || ref.Values["from_version"] != from || ref.Values["to_version"] != to {
		t.Fatal(ref, e)
	}
	if restored, e := n.osChanges("/boot"); e != nil || restored != from {
		t.Fatal(restored, e)
	}
}

func TestOSCancelRecoveryAuthenticatesRestoredEvidence(t *testing.T) {
	n := cancelFixture(t)
	ctx := WithGrant(t.Context(), catalog.OSCancel, []string{"host"})
	run := hash("receipt-fields")
	gen, e := n.OSCancelVersion(ctx, "7.4.1", "7.4.2")
	if e != nil {
		t.Fatal(e)
	}
	ref, e := n.CancelOS(ctx, "7.4.1", "7.4.2", gen, n.path("/state"), run)
	if e != nil {
		t.Fatal(e)
	}
	files, e := os.ReadDir(n.path("/boot"))
	if e != nil {
		t.Fatal(e)
	}
	var actual []string
	for _, f := range files {
		if f.IsDir() || !cancelBootFile(f.Name()) {
			continue
		}
		b, e := os.ReadFile(n.path("/boot/" + f.Name()))
		if e != nil {
			t.Fatal(e)
		}
		actual = append(actual, f.Name(), hash(string(b)))
	}
	if ref.Values["restored_sha256"] != hash(strings.Join(actual, "\x00")) {
		t.Fatal("receipt does not commit to the exact restored files")
	}
	path, e := cancelJournalPath(n.path("/state"), run, false)
	if e != nil {
		t.Fatal(e)
	}
	var j cancelJournal
	if e = disk.Load(path, &j); e != nil {
		t.Fatal(e)
	}
	j.RestoredSHA = strings.Repeat("e", 64)
	if e = disk.Save(path, &j); e != nil {
		t.Fatal(e)
	}
	if ref, e = n.RecoverOSCancel(ctx, n.path("/state"), run); e == nil || errors.Is(e, ErrNotApplied) || ref.Ref != "" {
		t.Fatal("trusted false committed digest", ref, e)
	}
}
