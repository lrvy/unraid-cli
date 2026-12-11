package adapters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

const cancelFlashPLG = installed + "/unRAIDServer.plg"
const cancelLivePLG = registered + "/unRAIDServer.plg"
const cancelReadme = "/usr/local/emhttp/plugins/unRAIDServer/README.md"
const normalOSReadme = "**Unraid OS**\n\nUnraid OS by [Lime Technology, Inc.](https://lime-technology.com).\n"

type cancelFile struct {
	path   string
	info   os.FileInfo
	digest string
}

// Refuse redirected or writable parent directories. A source file's identity
// as well as its bytes is checked before it is exchanged with a destination.
func cancelSnapshot(path string, allowLink bool) (cancelFile, error) {
	node := cancelFile{path: path}
	dir := filepath.Dir(path)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || real != dir {
		return node, errTarget
	}
	parent, err := os.Stat(dir)
	if err != nil || !parent.IsDir() || parent.Mode().Perm()&0022 != 0 || parent.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return node, errTarget
	}
	node.info, err = os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return node, nil
	}
	if err != nil {
		return node, err
	}
	stat := node.info.Sys().(*syscall.Stat_t)
	if stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		return node, errTarget
	}
	if allowLink && node.info.Mode()&os.ModeSymlink != 0 {
		node.digest, err = os.Readlink(path)
		return node, err
	}
	if !node.info.Mode().IsRegular() || node.info.Mode().Perm()&0022 != 0 {
		return node, errTarget
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return node, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !os.SameFile(node.info, st) {
		return node, errTarget
	}
	h := sha256.New()
	count, err := io.Copy(h, f)
	if err != nil || count != st.Size() {
		return node, errTarget
	}
	node.digest = hex.EncodeToString(h.Sum(nil))
	return node, nil
}

func (node cancelFile) generation() string {
	if node.info == nil {
		return "-"
	}
	st := node.info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d:%d:%d:%s", st.Dev, st.Ino, node.info.Size(), node.info.ModTime().UnixNano(), node.digest)
}

type cancelPair struct{ from, to cancelFile }

type osCancelPlan struct {
	boot, generation, restoredSHA, mounts        string
	files                                        []cancelPair
	flash, registration, builtin, readme, report cancelFile
}

var cancelLoopDevice = regexp.MustCompile(`^/dev/loop[0-9]+$`)

// rc.S bzmount attaches bzmodules at /usr and bzfirmware at /lib/firmware
// before overlaying them. mount(8) may show the backing path or /dev/loopN.
// Fastusr deliberately keeps its modules image in RAM across an update.
func (n NativeSoftware) cancelMounts(ctx context.Context, dir string) (string, error) {
	mounts, err := n.Tool.run(ctx, "/sbin/mount")
	if err != nil {
		return "", err
	}
	var observed []string
	for _, line := range strings.Split(mounts, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || f[1] != "on" || f[3] != "type" || f[4] != "squashfs" {
			continue
		}
		name := ""
		switch f[2] {
		case "/usr":
			name = "bzmodules"
		case "/lib/firmware":
			name = "bzfirmware"
		default:
			continue
		}
		source, device := f[0], ""
		if cancelLoopDevice.MatchString(source) {
			device = filepath.Base(source)
			source, err = file(n.path("/sys/class/block/" + device + "/loop/backing_file"))
			if err != nil {
				return "", errTarget
			}
		}
		if name == "bzmodules" && source == "/usr/bzmodules" {
			continue
		}
		if source != dir+"/"+name {
			return "", errTarget
		}
		observed = append(observed, name+":"+device)
	}
	if len(observed) == 0 {
		return "", errTarget
	}
	slices.Sort(observed)
	return strings.Join(observed, ","), nil
}

func (n NativeSoftware) cancelQueue() (string, error) {
	dir := n.path("/boot/config/plugins-nextboot")
	parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil || parent != filepath.Dir(dir) {
		return "", errTarget
	}
	st, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "absent", nil
	}
	if err != nil || !st.IsDir() {
		return "", errTarget
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		return "", errTarget
	}
	return "empty", nil
}

func cancelBootFile(name string) bool {
	if slices.Contains(osBootImages, strings.TrimSuffix(name, ".sha256")) {
		return true
	}
	return slices.Contains([]string{"changes.txt", "license.txt", "hardware", "make_bootable.bat", "make_bootable_linux", "make_bootable_mac", "memtest", "memtest.sha256", "memtest86", "memtest86.sha256", "syslinux.cfg-"}, name)
}

// Check every known boot image against the sidecar from its own directory,
// and bind ancillary files too (the stock script moves those alongside bz*).
func (n NativeSoftware) cancelImages(p *osCancelPlan) (string, error) {
	entries, err := os.ReadDir(n.path("/boot/previous"))
	if err != nil {
		return "", err
	}
	var restored, state []string
	for _, e := range entries {
		name := e.Name()
		if !cancelBootFile(name) {
			return "", errTarget
		}
		previous, err := cancelSnapshot(n.path("/boot/previous/"+name), false)
		if err != nil || previous.info == nil {
			return "", errTarget
		}
		active, err := cancelSnapshot(n.path("/boot/"+name), false)
		if err != nil {
			return "", errTarget
		}
		p.files = append(p.files, cancelPair{previous, active})
		restored = append(restored, name, previous.digest)
		state = append(state, name, previous.generation(), active.generation())
	}
	for _, dir := range []string{"/boot", "/boot/previous"} {
		for _, name := range osBootImages {
			sidecar, err := readReleaseFile(n.path(dir + "/" + name + ".sha256"))
			parts := strings.Fields(string(sidecar))
			match := false
			for _, pair := range p.files {
				node := pair.from
				if dir == "/boot" {
					node = pair.to
				}
				if filepath.Base(node.path) == name && node.info != nil && node.info.Size() > 0 && len(parts) > 0 && parts[0] == node.digest {
					match = true
					break
				}
			}
			if err != nil || !match {
				return "", errTarget
			}
		}
	}
	p.restoredSHA = hash(strings.Join(restored, "\x00"))
	return hash(strings.Join(state, "\x00")), nil
}

func (n NativeSoftware) cancelPlan(ctx context.Context, from, to string) (osCancelPlan, error) {
	var p osCancelPlan
	if err := authorize(ctx, catalog.OSCancel, "host"); err != nil {
		return p, err
	}
	if from == to || !osReleaseNumber.MatchString(from) || !osReleaseNumber.MatchString(to) {
		return p, ErrNotApplied
	}
	boot, running, err := n.osBoot()
	if err != nil || running != from {
		return p, ErrNotApplied
	}
	p.boot = boot
	current, err := n.osChanges("/boot")
	if err != nil || current != to {
		return p, ErrNotApplied
	}
	old, err := n.osChanges("/boot/previous")
	if err != nil || old != from {
		return p, ErrNotApplied
	}
	cmp, err := n.Tool.run(ctx, osPHP, "-r", osCompare, "--", to, from)
	if err != nil || cmp != "1" && cmp != "-1" {
		return p, ErrNotApplied
	}
	if cmp == "-1" {
		floor, e := n.Tool.run(ctx, osPHP, "-r", osCompare, "--", to, "7.4.1")
		if e != nil || floor != "0" && floor != "1" {
			return p, ErrNotApplied
		}
	}
	p.mounts, err = n.cancelMounts(ctx, "/boot/previous")
	if err != nil {
		return p, ErrNotApplied
	}
	queue, err := n.cancelQueue()
	if err != nil {
		return p, fmt.Errorf("%w: next boot plugin queue must be empty", ErrNotApplied)
	}
	for _, item := range []struct {
		path string
		out  *cancelFile
		link bool
	}{
		{cancelFlashPLG, &p.flash, false}, {cancelLivePLG, &p.registration, true}, {guiReleasePLG, &p.builtin, false}, {cancelReadme, &p.readme, false},
	} {
		*item.out, err = cancelSnapshot(n.path(item.path), item.link)
		if err != nil || item.out.info == nil {
			return p, ErrNotApplied
		}
	}
	if p.registration.digest != n.path(cancelFlashPLG) || p.readme.digest != hash("**REBOOT REQUIRED!**\n") {
		return p, ErrNotApplied
	}
	for _, x := range []struct {
		file    cancelFile
		version string
	}{{p.flash, to}, {p.builtin, from}} {
		b, err := readReleaseFile(x.file.path)
		m, e := parsePlugin(b)
		if err != nil || e != nil || hash(string(b)) != x.file.digest || m.Name != "unRAIDServer" || m.Version != x.version {
			return p, ErrNotApplied
		}
	}
	// The result directory is optional and lives under sticky /tmp.
	p.report.path = n.path(guiReleaseCache)
	reportDir := filepath.Dir(p.report.path)
	if _, e := os.Lstat(reportDir); !errors.Is(e, os.ErrNotExist) {
		p.report, err = cancelSnapshot(p.report.path, false)
		if err != nil {
			return p, ErrNotApplied
		}
	}
	images, err := n.cancelImages(&p)
	if err != nil {
		return p, ErrNotApplied
	}
	p.generation = hash(strings.Join([]string{catalog.OSCancel, from, to, boot, p.mounts, queue, images, p.flash.generation(), p.builtin.generation(), p.registration.generation(), p.readme.generation(), p.report.generation()}, "\x00"))
	return p, nil
}

func (n NativeSoftware) OSCancelVersion(ctx context.Context, from, to string) (string, error) {
	p, err := n.cancelPlan(ctx, from, to)
	return p.generation, err
}
