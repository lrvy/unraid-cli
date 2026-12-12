package adapters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// ErrOSRebootPending accompanies a receipt only after the next boot release is
// staged. The caller owns the reboot and can reconcile the receipt afterward.
var ErrOSRebootPending = errors.New("OS image staged, awaiting another boot")

const (
	osApplyAction    = "software.os_update.apply"
	osRollbackAction = "software.os_rollback"
	osCache          = "/tmp/plugins/unRAIDServer.plg"
	osManager        = pluginTool
	osPHP            = "/usr/bin/php"
	osCompare        = "echo version_compare($argv[1], $argv[2]);"
	osDowngrade      = "$_GET['version']=$argv[1]; require '/usr/local/emhttp/plugins/dynamix.plugin.manager/include/Downgrade.php';"
)

var (
	osReleaseNumber = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9]+(?:[.-][A-Za-z0-9]+)*)?$`)
	osBootUUID      = regexp.MustCompile(`^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	osReleaseHeader = regexp.MustCompile(`(?im)^#*\s*version[ \t]+([^\s]+)`)
)

// Plugin downloads and boot device updates can legitimately take longer than
// the short timeout on inventory commands. The native manager does its own
// validation and progress reporting; only state read back from disk is evidence.
func (n NativeSoftware) runSoftwareChange(ctx context.Context, executable string, args ...string) error {
	if n.Tool != nil {
		_, err := n.Tool.run(ctx, executable, args...)
		return err
	}
	if n.Root != "" {
		return errTarget
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOME=/root"}
	cmd.WaitDelay = time.Second
	return cmd.Run()
}

func (n NativeSoftware) osBoot() (string, string, error) {
	id, err := file(n.path("/proc/sys/kernel/random/boot_id"))
	if err != nil || !osBootUUID.MatchString(id) {
		return "", "", errTarget
	}
	s, err := file(n.path("/etc/unraid-version"))
	version := parseINI(s)[""]["version"]
	if err != nil || !osReleaseNumber.MatchString(version) {
		return "", "", errTarget
	}
	return id, version, nil
}

// The plugin manager reads this fixed cache as root. Require a regular file
// under a protected cache directory before using any of its bytes or metadata.
func (n NativeSoftware) osCandidate(ctx context.Context) (version, digest string, err error) {
	cache := n.path(osCache)
	if _, err = os.Lstat(cache); err != nil {
		return "", "", err
	}
	for _, path := range []string{filepath.Dir(cache), cache} {
		st, e := os.Lstat(path)
		if e != nil || st.Mode()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return "", "", errTarget
		}
	}
	data, err := regular(cache)
	if err != nil {
		return "", "", err
	}
	name, err := n.Tool.run(ctx, osManager, "name", cache)
	if err != nil || name != "unRAIDServer" {
		return "", "", errTarget
	}
	version, err = n.Tool.run(ctx, osManager, "version", cache)
	if err != nil || !osReleaseNumber.MatchString(version) {
		return "", "", errTarget
	}
	return version, hash(string(data)), nil
}

func (n NativeSoftware) OSUpdate(ctx context.Context) (Fields, error) {
	_, installed, err := n.osBoot()
	if err != nil {
		return Fields{}, err
	}
	out := Fields{map[string]string{"installed": installed, "status": "no cached update"}}
	out.Values["report_status"] = n.guiReleaseStatus(ctx, out.Values)
	cached, _, err := n.osCandidate(ctx)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		out.Values["status"] = "invalid cached update"
		return out, nil
	}
	cmp, err := n.Tool.run(ctx, osPHP, "-r", osCompare, "--", cached, installed)
	if err != nil || !slices.Contains([]string{"-1", "0", "1"}, cmp) {
		out.Values["status"] = "invalid cached update"
		return out, nil
	}
	out.Values["cached_version"] = cached
	out.Values["status"] = "up to date"
	if cmp == "1" {
		out.Values["status"] = "update available"
	}
	return out, nil
}

func (n NativeSoftware) osChanges(dir string) (string, error) {
	data, err := regular(n.path(dir + "/changes.txt"))
	if err != nil {
		return "", err
	}
	lines := strings.SplitN(string(data), "\n", 5)
	if len(lines) == 5 {
		lines = lines[:4]
	}
	match := osReleaseHeader.FindStringSubmatch(strings.Join(lines, "\n"))
	if len(match) != 2 || !osReleaseNumber.MatchString(match[1]) {
		return "", errTarget
	}
	return match[1], nil
}

var osBootImages = []string{"bzfirmware", "bzimage", "bzmodules", "bzroot", "bzroot-gui"}

// Stream large boot images. Validate each sidecar against its actual image
// before staging a rollback, and bind these bytes to the preflight generation.
func (n NativeSoftware) osImages(dir string) (string, error) {
	var hashes []string
	for _, name := range osBootImages {
		path := n.path(filepath.Join(dir, name))
		real, err := filepath.EvalSymlinks(path)
		if err != nil || real != path {
			return "", errTarget
		}
		st, err := os.Stat(path)
		if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
			return "", errTarget
		}
		data, err := regular(path + ".sha256")
		if err != nil {
			return "", err
		}
		fields := strings.Fields(string(data))
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		ce := f.Close()
		actual := hex.EncodeToString(h.Sum(nil))
		if err != nil || ce != nil || len(fields) == 0 || fields[0] != actual {
			return "", errTarget
		}
		hashes = append(hashes, actual)
	}
	return strings.Join(hashes, ":"), nil
}

func (n NativeSoftware) osPrevious() (string, string, error) {
	entries, err := os.ReadDir(n.path("/boot/previous"))
	if err != nil {
		return "", "", err
	}
	// Downgrade.php moves every non-hidden entry to /boot. Reject unexpected
	// files or directories so the restore cannot replace local configuration.
	for _, entry := range entries {
		name := strings.TrimSuffix(entry.Name(), ".sha256")
		releaseFile := slices.Contains(osBootImages, name) || slices.Contains([]string{
			"hardware", "changes.txt", "license.txt", "make_bootable.bat", "make_bootable_mac", "make_bootable_linux", "memtest", "memtest86", "syslinux.cfg-",
		}, name)
		if !entry.Type().IsRegular() || !releaseFile {
			return "", "", errTarget
		}
	}
	version, err := n.osChanges("/boot/previous")
	if err != nil {
		return "", "", err
	}
	digest, err := n.osImages("/boot/previous")
	return version, digest, err
}

type osTransition struct {
	boot, installed, target, digest string
	prepared                        *PreparedOSRelease
	identity                        string
}

func (t osTransition) generation(action string) string {
	base := hash(strings.Join([]string{action, t.boot, t.installed, t.target, t.digest}, ":"))
	if t.prepared != nil {
		return t.prepared.generation(base, t.identity)
	}
	return base
}

func (t osTransition) intent() string {
	if t.prepared != nil {
		return "os-selected:" + t.boot + ":" + t.target + ":" + t.generation(osApplyAction)
	}
	return "os:" + t.boot + ":" + t.target + ":" + hash(t.digest)
}

func (n NativeSoftware) osTransition(ctx context.Context, action string, selected ...PreparedOSRelease) (osTransition, error) {
	var t osTransition
	if len(selected) > 0 {
		if len(selected) != 1 || action != osApplyAction || authorize(ctx, action, "host") != nil || !selected[0].valid() {
			return t, ErrNotApplied
		}
		t.prepared = &selected[0]
	}
	var err error
	t.boot, t.installed, err = n.osBoot()
	if err != nil {
		return t, err
	}
	next, err := n.osChanges("/boot")
	if err != nil || next != t.installed {
		return t, errTarget
	}
	state, err := file(n.path("/var/local/emhttp/var.ini"))
	array := parseINI(state)[""]
	if err != nil || array["mdState"] != "STOPPED" || array["fsState"] != "Stopped" {
		return t, errTarget
	}
	want := "1"
	switch action {
	case osApplyAction:
		t.target, t.digest, err = n.osCandidate(ctx)
	case osRollbackAction:
		want = "-1"
		t.target, t.digest, err = n.osPrevious()
	default:
		return t, errTarget
	}
	if err != nil {
		return t, err
	}
	cmp, err := n.Tool.run(ctx, osPHP, "-r", osCompare, "--", t.target, t.installed)
	if t.prepared != nil {
		if err != nil || cmp != "-1" && cmp != "1" || t.target != t.prepared.Version || t.digest != t.prepared.PluginSHA256 {
			return t, ErrNotApplied
		}
		t.identity, err = n.preparedPublisherIdentity(t.target, t.prepared.ReleaseSHA256, t.digest)
		if err != nil || t.identity == "" {
			return t, ErrNotApplied
		}
		return t, nil
	}
	if err != nil || cmp != want {
		return t, errTarget
	}
	return t, nil
}

func (n NativeSoftware) OSVersion(ctx context.Context, action string, selected ...PreparedOSRelease) (string, error) {
	t, err := n.osTransition(ctx, action, selected...)
	if err != nil {
		return "", err
	}
	return t.generation(action), nil
}

// OSIntent captures the boot and expected release before dispatch. Persisting
// it lets a restarted agent verify even a manager interrupted after staging.
func (n NativeSoftware) OSIntent(ctx context.Context, action, expected string, selected ...PreparedOSRelease) (Reference, error) {
	if err := authorize(ctx, action, "host"); err != nil {
		return Reference{}, err
	}
	t, e := n.osTransition(ctx, action, selected...)
	if e != nil {
		return Reference{}, e
	}
	if expected == "" || t.generation(action) != expected {
		return Reference{}, ErrNotApplied
	}
	return Reference{Ref: t.intent()}, nil
}

// Keep the plan's PLG visible to every stock metadata and install read. A
// simultaneous stock check or a prepare request can replace the normal cache
// after preflight. Only this one path is bound inside the child namespace.
const applyOSRun = `set -eu
cache=/tmp/plugins/unRAIDServer.plg
/sbin/mount --bind "$1" "$cache"
/sbin/mount -o remount,bind,ro "$cache"
exec /usr/local/emhttp/plugins/dynamix.plugin.manager/scripts/plugin update unRAIDServer.plg`

func (n NativeSoftware) applyPinnedOS(ctx context.Context, t osTransition) (string, error) {
	data, err := readReleaseFile(n.path(osCache))
	if err != nil || hash(string(data)) != t.digest {
		return "", ErrNotApplied
	}
	m, err := parsePlugin(data)
	if err != nil || m.Name != "unRAIDServer" || m.Version != t.target {
		return "", ErrNotApplied
	}
	dir, err := os.MkdirTemp(n.path("/tmp"), ".unraid-cli-os-install-")
	if err != nil {
		return "", ErrNotApplied
	}
	defer os.RemoveAll(dir)
	frozen := filepath.Join(dir, "unRAIDServer.plg")
	if err := os.WriteFile(frozen, data, 0400); err != nil {
		return "", ErrNotApplied
	}
	if t.prepared != nil {
		if err := n.freezePreparedOSArchive(ctx, dir, data, *t.prepared); err != nil {
			return "", ErrNotApplied
		}
		expectedImages, err := preparedOSImages(filepath.Join(dir, "selected.zip"), t.target)
		if err != nil {
			return "", ErrNotApplied
		}
		// The protected mount point needs no payload space on /run.
		view, err := os.MkdirTemp(n.path("/run"), ".unraid-cli-os-view-")
		if err != nil {
			return "", ErrNotApplied
		}
		defer os.Remove(view)
		// A download can outlast a registration or array-state change.
		now, err := n.osTransition(ctx, osApplyAction, *t.prepared)
		if err != nil || now.intent() != t.intent() {
			return "", ErrNotApplied
		}
		return expectedImages, n.runSoftwareChange(ctx, "/usr/bin/unshare", "--mount", "--propagation", "private", "--", "/bin/sh", "-c", installPreparedOSRun, "unraid-os-install", dir, view)
	}
	return "", n.runSoftwareChange(ctx, "/usr/bin/unshare", "--mount", "--propagation", "private", "--", "/bin/sh", "-c", applyOSRun, "unraid-os-update", frozen)
}

func (n NativeSoftware) OSChange(ctx context.Context, action, intent string, selected ...PreparedOSRelease) (Reference, error) {
	if err := authorize(ctx, action, "host"); err != nil {
		return Reference{}, err
	}
	t, err := n.osTransition(ctx, action, selected...)
	if err != nil {
		return Reference{}, fmt.Errorf("%w: release unavailable or array not stopped", ErrNotApplied)
	}
	if intent != t.intent() {
		return Reference{}, ErrNotApplied
	}
	expectedImages := t.digest
	if action == osApplyAction {
		expectedImages, err = n.applyPinnedOS(ctx, t)
	} else {
		err = n.runSoftwareChange(ctx, osPHP, "-d", "short_open_tag=1", "-r", osDowngrade, "--", t.target)
	}
	if err != nil {
		return Reference{}, err
	}
	staged, err := n.osChanges("/boot")
	if err != nil || staged != t.target {
		return Reference{}, errTarget
	}
	digest, err := n.osImages("/boot")
	if err != nil || expectedImages != "" && digest != expectedImages {
		return Reference{}, errTarget
	}
	return Reference{Ref: StagedOSReference(t.intent())}, ErrOSRebootPending
}

func (n NativeSoftware) OSVerify(_ context.Context, ref string) (bool, error) {
	// A selected release intent is recorded before dispatch. Only the
	// post-staging receipt can establish verified archive and boot images.
	if strings.HasPrefix(ref, "os-selected:") {
		return false, nil
	}
	parts := strings.Split(ref, ":")
	if len(parts) == 4 {
		if digest, e := hex.DecodeString(parts[3]); e != nil || len(digest) != sha256.Size {
			return false, errTarget
		}
		parts = parts[:3]
	}
	if len(parts) != 3 || parts[0] != "os" || !osBootUUID.MatchString(parts[1]) || !osReleaseNumber.MatchString(parts[2]) {
		return false, errTarget
	}
	boot, version, err := n.osBoot()
	if err != nil {
		return false, err
	}
	if boot == parts[1] {
		return false, nil
	}
	if version != parts[2] {
		return false, errors.New("new boot is running a different OS release")
	}
	return true, nil
}
