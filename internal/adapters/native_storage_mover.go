package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const moverProgram = "/usr/local/sbin/mover"
const moverAction = "storage.mover.run"

func (n NativeStorage) MoverVersion(ctx context.Context) (string, error) {
	state, err := n.arrayStatus()
	if err != nil {
		return "", err
	}
	if state["fsState"] != "Started" || state["mdState"] != "STARTED" || state["shareUser"] != "e" || state["mdResync"] != "0" || state["mdResyncPos"] != "0" || state["shareMoverActive"] != "no" {
		return "", errTarget
	}
	active, err := n.moverRunning()
	if err != nil || active {
		return "", errTarget
	}
	disks, err := n.diskRecords()
	if err != nil {
		return "", err
	}
	mounts := map[string]Fields{}
	for name, disk := range disks {
		if disk["fsStatus"] == "Mounted" && (disk["type"] == "Data" || disk["type"] == "Cache") {
			mounts[name] = selected(disk, "type", "id", "fsStatus")
		}
	}
	if len(mounts) == 0 {
		return "", errTarget
	}
	cfg := n.moverConfig
	if cfg == "" {
		cfg = "/boot/config"
	}
	shareCfg, present, err := optionalMoverFile(filepath.Join(cfg, "share.cfg"))
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(filepath.Join(cfg, "shares"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	versions := map[string]string{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".cfg") {
			continue
		}
		if err = ctx.Err(); err != nil {
			return "", err
		}
		data, err := regular(filepath.Join(cfg, "shares", entry.Name()))
		if err != nil {
			return "", err
		}
		versions[entry.Name()] = hash(string(data))
	}
	return storageDigest([]any{selected(state, "sbEvents", "mdState", "fsState", "shareUser"), mounts, present, hash(string(shareCfg)), versions}), nil
}

var moverRunID = regexp.MustCompile("^[0-9a-f]{64}$")

func moverRunDir(state, id string) (string, error) {
	if !moverRunID.MatchString(id) {
		return "", errTarget
	}
	return filepath.Join(state, "native-tasks", "mover", id), nil
}

// The detached supervisor records only fixed native lifecycle messages, the
// exact child PID and its exit code. Full native output can contain filenames.
const moverSupervisor = `
umask 077
/bin/sh -c 'echo "$$" > child.tmp && mv child.tmp child || exit 1
exec "$1" start 2>&1 >/dev/null' mover-child "$1" | while IFS= read -r line; do
 case "$line" in
   'mover: started') : > started ;;
   'mover: finished') : > finished ;;
   'mover: already running') : > busy ;;
 esac
done
code=${PIPESTATUS[0]}
printf '%s\n' "$code" > exit.tmp && mv exit.tmp exit
`

func (n NativeStorage) StartMover(ctx context.Context, state, id string) error {
	supervisor, err := n.launchMover(ctx, state, id)
	if err != nil {
		return err
	}
	go func() { _ = supervisor.Wait() }()
	return nil
}

// The caller reaps the detached supervisor, which publishes exit only after
// the lifecycle output has been fully consumed and its markers written.
func (n NativeStorage) launchMover(ctx context.Context, state, id string) (*exec.Cmd, error) {
	if err := authorize(ctx, moverAction, "host"); err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	if _, err := n.MoverVersion(ctx); err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	dir, err := moverRunDir(state, id)
	if err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	if err = os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return nil, err
	}
	boot, err := n.moverBootVersion()
	if err != nil || boot == "" {
		return nil, ErrNotApplied
	}
	if err = disk.Write(filepath.Join(dir, "boot"), []byte(hash(boot))); err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	program := n.moverBinary
	if program == "" {
		program = moverProgram
	}
	cmd := exec.Command("/bin/bash", "-c", moverSupervisor, "mover-observer", program)
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOME=/root"}
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	return cmd, nil
}

func (n NativeStorage) ObserveMover(ctx context.Context, state, id string) (string, Reference, error) {
	dir, err := moverRunDir(state, id)
	if err != nil {
		return "", Reference{}, err
	}
	prior, err := file(filepath.Join(dir, "boot"))
	if err != nil {
		return "", Reference{}, err
	}
	ref := Reference{Ref: id, Values: map[string]string{}}
	// exit is the supervisor's publication barrier. Read it before the marker
	// files, so terminal evidence comes from the completed pipeline.
	code, exitErr := file(filepath.Join(dir, "exit"))
	pid, err := file(filepath.Join(dir, "child"))
	if err != nil || !validMoverPID(pid) {
		return "unknown", ref, nil
	}
	ref.Values["pid"] = pid
	started := pathExists(filepath.Join(dir, "started"))
	if exitErr == nil {
		n, err := strconv.Atoi(code)
		if err != nil || n < 0 || n > 255 {
			return "unknown", ref, nil
		}
		ref.Values["exit_code"] = code
		if n == 0 && started && pathExists(filepath.Join(dir, "finished")) {
			ref.Values["state"] = "finished"
			return "succeeded", ref, nil
		}
		if n == 1 && !started && pathExists(filepath.Join(dir, "busy")) {
			ref.Values["state"] = "already_running"
			return "failed", ref, nil
		}
		return "unknown", ref, nil
	}
	boot, err := n.moverBootVersion()
	if err != nil || hash(boot) != prior {
		return "unknown", ref, nil
	}
	pidfile := n.moverPID
	if pidfile == "" {
		pidfile = "/var/run/mover.pid"
	}
	if started {
		// Validate the immutable child PID in procfs. The global pidfile can be
		// replaced by the next mover between reads.
		n.moverPID = filepath.Join(dir, "child")
		active, err := n.moverRunning()
		if err == nil && active {
			current, present, err := optionalMoverFile(pidfile)
			if err == nil && present && strings.TrimSpace(string(current)) == pid {
				ref.Values["state"] = "started"
				return "running", ref, nil
			}
		}
	}
	return "unknown", ref, nil
}

func (n NativeStorage) moverBootVersion() (string, error) {
	if n.moverBoot != nil {
		return n.moverBoot()
	}
	return bootVersion()
}

func validMoverPID(s string) bool { n, err := strconv.ParseUint(s, 10, 31); return err == nil && n > 0 }
func pathExists(name string) bool {
	st, err := os.Lstat(name)
	return err == nil && st.Mode().IsRegular()
}

func (f FakeStorage) MoverVersion(ctx context.Context) (string, error) {
	defer f.locked("version")()
	if f.ArrayState["mdState"] != "STARTED" || f.ParityState["active"] == "true" || f.ArrayState["shareMoverActive"] == "yes" {
		return "", errTarget
	}
	return storageDigest([]any{f.Versions["host"], f.ArrayState, f.Configs}), nil
}
func (f FakeStorage) StartMover(ctx context.Context, state, id string) error {
	if authorize(ctx, moverAction, "host") != nil {
		return ErrNotApplied
	}
	defer f.locked(moverAction)()
	if f.Fail["host"] || !moverRunID.MatchString(id) {
		return ErrNotApplied
	}
	if _, ok := f.Tasks[id]; ok {
		return fmt.Errorf("mover task already exists")
	}
	f.Tasks[id] = "running"
	f.ArrayState["shareMoverActive"] = "yes"
	return nil
}
func (f FakeStorage) ObserveMover(ctx context.Context, state, id string) (string, Reference, error) {
	defer f.locked("observeMover")()
	switch status := f.Tasks[id]; status {
	case "running", "succeeded", "failed", "unknown":
		return status, Reference{Ref: id, Values: map[string]string{"state": status}}, nil
	}
	return "", Reference{}, errTarget
}
