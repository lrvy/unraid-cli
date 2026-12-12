package adapters

import (
	"archive/zip"
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const FlashBackupCreate = "storage.flash.backup.create"
const FlashBackupDownload = "storage.flash.backup.download"
const flashTool = "/usr/local/emhttp/webGui/scripts/flash_backup"

var backupBasename = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,151}-boot-backup-[0-9]{8}-[0-9]{4}\.zip$`)

type flashSource struct{ boot, mountInfo, mountRoot, tool string }

func (n NativeStorage) FlashVersion(_ context.Context) (string, error) {
	boot := cmp.Or(n.flash.boot, "/boot")
	mounts, err := file(cmp.Or(n.flash.mountInfo, "/proc/self/mountinfo"))
	if err != nil {
		return "", errTarget
	}
	var mount string
	for line := range strings.SplitSeq(mounts, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 6 && strings.HasPrefix(fields[4], boot+"/") {
			return "", errTarget
		}
		if len(fields) > 6 && fields[4] == boot {
			if mount != "" {
				return "", errTarget
			}
			mount = line
		}
	}
	if mount == "" {
		return "", errTarget
	}
	for _, p := range []string{"bzimage", "config"} {
		st, err := os.Lstat(filepath.Join(boot, p))
		if err != nil || p == "config" && !st.IsDir() || p == "bzimage" && !st.Mode().IsRegular() {
			return "", errTarget
		}
	}
	return hash(mount), nil
}
func (n NativeStorage) FlashBackup(ctx context.Context, version string, level int, w io.Writer, started func() error) error {
	if err := authorize(ctx, FlashBackupCreate, "host"); err != nil {
		return ErrNotApplied
	}
	current, err := n.FlashVersion(ctx)
	if err != nil || current != version || level < 0 || level > 9 {
		return ErrNotApplied
	}
	// The native zip follows symlinks. A flash tree with links could pull
	// in off-device files, including the actively growing archive itself.
	boot := cmp.Or(n.flash.boot, "/boot")
	err = filepath.WalkDir(boot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return errTarget
		}
		return ctx.Err()
	})
	if err != nil {
		return ErrNotApplied
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	cmd := exec.CommandContext(ctx, cmp.Or(n.flash.tool, flashTool), strconv.Itoa(level))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdout = w
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	// Never forward the native script's stderr or archive bytes to logs.
	if err = cmd.Start(); err != nil {
		return ErrNotApplied
	}
	if err = started(); err != nil {
		cancel()
		_ = cmd.Wait()
		return errors.New("backup start receipt unavailable")
	}
	if err = cmd.Wait(); err != nil {
		return errors.New("native backup stream did not finish")
	}
	after, err := n.FlashVersion(ctx)
	if err != nil || after != version {
		return errors.New("boot device changed during backup")
	}
	return nil
}
func (n NativeStorage) SavedFlash(ctx context.Context, name string, w io.Writer) error {
	if err := authorize(ctx, FlashBackupDownload, "host"); err != nil || !backupBasename.MatchString(name) {
		return ErrNotApplied
	}
	mnt := cmp.Or(n.flash.mountRoot, "/mnt")
	boot := cmp.Or(n.flash.boot, "/boot")
	candidates := []string{filepath.Join(boot, name)}
	for _, base := range []string{mnt, filepath.Join(mnt, "user")} {
		list, err := os.ReadDir(base)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return errTarget
		}
		for _, e := range list {
			if e.IsDir() {
				candidates = append(candidates, filepath.Join(base, e.Name(), name))
			}
		}
	}
	var selected *os.File
	defer func() {
		if selected != nil {
			selected.Close()
		}
	}()
	for _, p := range candidates {
		st, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		real, e := filepath.EvalSymlinks(p)
		if err != nil || e != nil || real != p || !st.Mode().IsRegular() {
			return errTarget
		}
		f, e := os.Open(p)
		if e != nil {
			return errTarget
		}
		stat, e := f.Stat()
		if e != nil || !os.SameFile(st, stat) || selected != nil {
			f.Close()
			return errTarget
		}
		selected = f
	}
	if selected == nil {
		return os.ErrNotExist
	}
	before, e := selected.Stat()
	if e != nil {
		return errTarget
	}
	_, e = io.Copy(w, selected)
	if e != nil {
		return e
	}
	after, e := selected.Stat()
	if e != nil || after.Size() != before.Size() || after.ModTime() != before.ModTime() {
		return errTarget
	}
	return ctx.Err()
}
func (f FakeStorage) FlashVersion(context.Context) (string, error) {
	defer f.locked("flashVersion")()
	return f.Versions["host"], nil
}
func syntheticFlash(w io.Writer) error {
	z := zip.NewWriter(w)
	for _, name := range []string{"bzimage", "config/ident.cfg"} {
		entry, e := z.Create(name)
		if e != nil {
			return e
		}
		if _, e = io.WriteString(entry, "generated fixture"); e != nil {
			return e
		}
	}
	return z.Close()
}
func (f FakeStorage) FlashBackup(ctx context.Context, version string, level int, w io.Writer, started func() error) error {
	if authorize(ctx, FlashBackupCreate, "host") != nil || level < 0 || level > 9 {
		return ErrNotApplied
	}
	f.mu.Lock()
	valid := f.Versions["host"] == version && version != "" && !f.Fail["flash"]
	f.Calls["flashBackup"]++
	f.mu.Unlock()
	if !valid {
		return ErrNotApplied
	}
	if e := started(); e != nil {
		return e
	}
	return syntheticFlash(w)
}
func (f FakeStorage) SavedFlash(ctx context.Context, name string, w io.Writer) error {
	if authorize(ctx, FlashBackupDownload, "host") != nil || !backupBasename.MatchString(name) {
		return ErrNotApplied
	}
	defer f.locked("savedFlash")()
	if name != "fixture-v7.4.1-boot-backup-20200101-0000.zip" {
		return os.ErrNotExist
	}
	return syntheticFlash(w)
}
