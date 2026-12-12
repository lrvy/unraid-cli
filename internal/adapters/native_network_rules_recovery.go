package adapters

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const rulesRecoveryDir = "/boot/config/plugins/unraid-cli/recovery/interface-rules"

type rulesBackup struct {
	Data     []byte
	Hash     string
	Mode     os.FileMode
	UID, GID int
}

func readRulesFile(path string) (rulesBackup, error) {
	var result rulesBackup
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path {
		return result, errTarget
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return result, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return result, errTarget
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return result, err
	}
	after, err := f.Stat()
	if err != nil || st.Mode() != after.Mode() || !st.ModTime().Equal(after.ModTime()) || int64(len(b)) != after.Size() {
		return result, errTarget
	}
	owner, finalOwner := st.Sys().(*syscall.Stat_t), after.Sys().(*syscall.Stat_t)
	if owner.Uid != finalOwner.Uid || owner.Gid != finalOwner.Gid {
		return result, errTarget
	}
	return rulesBackup{b, disk.Hash(b), st.Mode(), int(owner.Uid), int(owner.Gid)}, nil
}

func (b rulesBackup) matches(other rulesBackup) bool {
	return b.Hash == other.Hash && b.Mode == other.Mode && b.UID == other.UID && b.GID == other.GID
}

type rulesCheckpoint struct {
	Before rulesBackup
	After  string
}

// All local Agent writers and the console use the same directory inode, even
// when an atomic write has replaced the rule file itself.
func (n NativeNetwork) lockRules() (func(), error) {
	dir, err := os.OpenFile(n.path("/boot/config"), syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		dir.Close()
		return nil, err
	}
	return func() { _ = dir.Close() }, nil
}

func (n NativeNetwork) rulesCheckpoint(before rulesBackup, after []byte) (string, func() error, error) {
	root := n.path("/boot/config")
	for _, part := range strings.Split(strings.TrimPrefix(rulesRecoveryDir, "/boot/config/"), "/") {
		root = filepath.Join(root, part)
		if err := os.Mkdir(root, 0700); err != nil && !os.IsExist(err) {
			return "", nil, err
		}
		if st, err := os.Lstat(root); err != nil || !st.IsDir() {
			return "", nil, errTarget
		}
	}
	latest := filepath.Join(root, "latest")
	var previous []byte
	if _, err := os.Lstat(latest); err == nil {
		previous, err = regular(latest)
		if err != nil || !routeRecoveryID.Match(previous) {
			return "", nil, errTarget
		}
	} else if !os.IsNotExist(err) {
		return "", nil, err
	}
	id := disk.ID()
	dir := filepath.Join(root, id)
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", nil, err
	}
	if err := disk.Save(filepath.Join(dir, "checkpoint.json"), rulesCheckpoint{before, disk.Hash(after)}); err != nil {
		return "", nil, err
	}
	// Publish the recovery pointer before changing either the rule file or marker.
	if err := disk.Write(latest, []byte(id)); err != nil {
		return "", nil, err
	}
	// A rejected publication must not displace the last successful undo point.
	rewind := func() error {
		curr, err := regular(latest)
		if err != nil || string(curr) != id {
			return errTarget
		}
		if previous == nil {
			return os.Remove(latest)
		}
		return disk.Write(latest, previous)
	}
	return dir, rewind, nil
}

func moveRulesExclusive(source, dest string) error {
	src, err := os.OpenRoot(filepath.Dir(source))
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenRoot(filepath.Dir(dest))
	if err != nil {
		return err
	}
	defer dst.Close()
	return renameShareFile(fileEndpoint{src, filepath.Base(source)}, fileEndpoint{dst, filepath.Base(dest)}, true)
}

// Stock WebGUI writers do not take our advisory lock. Keep the displaced
// inode as a durable witness and use an exclusive rename for publication.
// A writer creating a newer destination in the interval wins.
func (n NativeNetwork) replaceRules(dir, phase string, from rulesBackup, to []byte) error {
	path := n.path(networkRulesConfig)
	current, err := readRulesFile(path)
	if err != nil || !from.matches(current) {
		return ErrNotApplied
	}
	stage := filepath.Join(dir, phase+".new")
	held := filepath.Join(dir, phase+".previous")
	if err = disk.WriteOwned(stage, to, from.Mode, from.UID, from.GID); err != nil {
		return ErrNotApplied
	}
	if err = moveRulesExclusive(path, held); err != nil {
		return ErrNotApplied
	}
	displaced, err := readRulesFile(held)
	if err != nil || !from.matches(displaced) {
		if err := moveRulesExclusive(held, path); err != nil {
			return errors.New("concurrent interface rule change retained in local recovery directory")
		}
		return ErrNotApplied
	}
	if err = moveRulesExclusive(stage, path); err != nil {
		// Rewind the pointer only if no other publisher claimed the pathname.
		if e := moveRulesExclusive(held, path); e == nil {
			return ErrNotApplied
		}
		return err
	}
	for _, d := range []string{dir, filepath.Dir(path)} {
		fd, err := os.Open(d)
		if err != nil {
			return err
		}
		err = fd.Sync()
		fd.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func (n NativeNetwork) markRulesPending() error {
	path := n.path(networkRulesMarker)
	marker, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err == nil {
		return marker.Close()
	}
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return errTarget
	}
	return nil
}

// RecoverInterfaceRules is console-only. It also works when the names or NIC
// inventory changed at boot. Recovery stages the old file for native rc.udev.
func (n NativeNetwork) RecoverInterfaceRules() (Reference, error) {
	unlock, err := n.lockRules()
	if err != nil {
		return Reference{}, err
	}
	defer unlock()
	base := n.path(rulesRecoveryDir)
	raw, err := regular(filepath.Join(base, "latest"))
	if err != nil || !routeRecoveryID.Match(raw) {
		return Reference{}, errTarget
	}
	dir := filepath.Join(base, string(raw))
	raw, err = regular(filepath.Join(dir, "checkpoint.json"))
	var j rulesCheckpoint
	if err != nil || json.Unmarshal(raw, &j) != nil || j.Before.Hash != disk.Hash(j.Before.Data) || len(j.After) != 64 {
		return Reference{}, errTarget
	}
	path := n.path(networkRulesConfig)
	// A power loss between park and publish can leave the name absent.
	// Republish the exact displaced inode without replacing a newer file.
	if _, err = os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		for _, phase := range []string{"restore", "apply"} {
			held := filepath.Join(dir, phase+".previous")
			// A successful exclusive publication consumes the staged file.
			// Its subsequent absence from the live path is an external deletion.
			if _, e := os.Lstat(filepath.Join(dir, phase+".new")); e != nil {
				continue
			}
			if _, e := os.Lstat(held); e == nil {
				if err = moveRulesExclusive(held, path); err != nil {
					return Reference{}, err
				}
				break
			}
		}
	}
	current, err := readRulesFile(path)
	if err != nil {
		return Reference{}, err
	}
	if !j.Before.matches(current) {
		expected := j.Before
		expected.Hash = j.After
		if !expected.matches(current) {
			return Reference{}, errors.New("saved interface rules or metadata changed since this update")
		}
		if err = n.replaceRules(dir, "restore", current, j.Before.Data); err != nil {
			return Reference{}, err
		}
	}
	if err = n.markRulesPending(); err != nil {
		return Reference{}, err
	}
	observed, err := readRulesFile(path)
	if err != nil || !j.Before.matches(observed) || !bytes.Equal(j.Before.Data, observed.Data) {
		return Reference{}, errTarget
	}
	return Reference{Ref: observed.Hash}, nil
}
