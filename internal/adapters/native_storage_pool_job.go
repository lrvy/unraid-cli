package adapters

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

type poolTask struct {
	Run, Action, Disk, Pool, Operation, Generation, Boot, Profile string
	Program                                                       string
	Arguments                                                     []string
}

// Keep the foreground native process attached to an independent supervisor.
// A completion record belongs to this invocation even when a later scrub
// replaces the pool's last-scrub summary, or a balance finishes between polls.
const poolSupervisor = `
/bin/sh -c 'printf "%s\n" "$$" > pid.tmp && mv pid.tmp pid || exit 1
case "${1##*/}:$2" in btrfs:balance) umask 077; exec >balance-output 2>&1 ;; esac
exec "$@"' pool-worker "$@"
code=$?
# Take the terminal observation before publishing the exit marker. A later
# administrator's scrub must not supply completion evidence for this one.
case "${1##*/}:$2" in
 zpool:trim) "$1" status -tLP "$4" ;;
 zpool:scrub)
  "$1" status -P "$4" | while IFS= read -r line; do
   case "$line" in
    *"scan: scrub repaired "*" with 0 errors on "*) echo finished ;;
    *"scan: scrub repaired "*" errors on "*) echo errors ;;
    *"scan: scrub canceled on "*) echo aborted ;;
   esac
  done ;;
 btrfs:scrub)
  "$1" scrub status "$5" | while read -r key value; do
   case "$key:$value" in Status::finished) echo finished ;; Status::aborted|Status::interrupted) echo aborted ;; esac
  done ;;
 btrfs:balance)
  case "$4" in -dconvert=*)
   "$1" filesystem df --raw "$6" > profiles.tmp && mv profiles.tmp profiles
   ;;
  esac
  echo balance-output ;;
esac > terminal.tmp
mv terminal.tmp terminal || exit 1
printf '%s\n' "$code" > exit.tmp && mv exit.tmp exit
`

var balanceDoneLine = regexp.MustCompile(`^Done, had to relocate [0-9]+ out of [0-9]+ chunks$`)

// btrfs-progs returns zero for a completed, canceled or paused balance. Only
// the foreground worker's output distinguishes these outcomes for this run.
func balanceWorkerTerminal(output string) string {
	var terminal string
	for line := range strings.SplitSeq(output, "\n") {
		var event string
		switch {
		case line == "balance canceled by user":
			event = "aborted"
		case line == "balance paused by user":
			event = "paused"
		case balanceDoneLine.MatchString(line):
			event = "finished"
		default:
			continue
		}
		if terminal != "" && terminal != event {
			return ""
		}
		terminal = event
	}
	return terminal
}

func launchPoolCommand(dir, program string, args ...string) error {
	scriptArgs := append([]string{"-c", poolSupervisor, "pool-supervisor", program}, args...)
	cmd := exec.Command("/bin/sh", scriptArgs...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOME=/root"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if e := cmd.Start(); e != nil {
		return e
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (n NativeStorage) launchPoolJob(ctx context.Context, c poolCheck, action, diskID, pool, state, runID string) (string, Reference, error) {
	dir, e := poolTaskDir(state, runID)
	if e != nil {
		return "failed", Reference{}, ErrNotApplied
	}
	boot, e := n.moverBootVersion()
	if e != nil || boot == "" {
		return "failed", Reference{}, ErrNotApplied
	}
	task := poolTask{Run: runID, Action: action, Disk: diskID, Pool: pool, Operation: c.Job.Operation, Profile: c.Job.Profile, Generation: c.ID.Generation, Boot: hash(boot)}
	switch {
	case c.ID.FS == "zfs":
		task.Program = zpoolProgram
		task.Arguments = []string{"scrub", "-w", c.ID.Name}
	case c.Job.Profile != "":
		p := btrfsConversions[c.Job.Profile]
		task.Program = btrfsProgram
		task.Arguments = []string{"balance", "start", "-dconvert=" + p.data + ",soft", "-mconvert=" + p.metadata + ",soft", c.ID.Mount}
	case c.Job.Operation == "balance":
		task.Program = btrfsProgram
		task.Arguments = []string{"balance", "start", "--full-balance", c.ID.Mount}
	default:
		task.Program = btrfsProgram
		task.Arguments = []string{"scrub", "start", "-B", c.ID.Mount}
	}
	if e = os.MkdirAll(filepath.Dir(dir), 0700); e != nil {
		return "failed", Reference{}, ErrNotApplied
	}
	if e = os.Mkdir(dir, 0700); e != nil {
		return "unknown", Reference{}, e
	}
	if e = disk.Save(filepath.Join(dir, "job.json"), task); e != nil {
		return "failed", Reference{}, ErrNotApplied
	}
	// Preparing the private run directory can involve slow storage. Recheck
	// the bound membership and job state immediately before starting the worker.
	current, verifyErr := n.poolCheck(ctx, action, diskID, pool, c.Job.input(), true)
	if verifyErr != nil || current.Version != c.Version {
		return "failed", Reference{}, ErrNotApplied
	}
	launch := n.poolLaunch
	if launch == nil {
		launch = launchPoolCommand
	}
	if e = launch(dir, task.Program, task.Arguments...); e != nil {
		return "failed", Reference{}, errors.Join(ErrNotApplied, e)
	}
	deadline := time.Now().Add(1 * time.Second)
	for {
		status, ref, err := n.ObservePool(ctx, state, runID)
		if status != "unknown" || time.Now().After(deadline) || ctx.Err() != nil {
			return status, ref, err
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (n NativeStorage) ObservePool(ctx context.Context, state, runID string) (string, Reference, error) {
	dir, e := poolTaskDir(state, runID)
	if e != nil {
		return "unknown", Reference{}, e
	}
	var m poolTask
	if e = disk.Load(filepath.Join(dir, "job.json"), &m); e != nil || m.Run != runID || !strings.HasSuffix(m.Action, ".start") ||
		authorize(ctx, m.Action, poolKeys(m.Disk, m.Pool)...) != nil {
		return "unknown", Reference{}, errTarget
	}
	ref := Reference{Ref: runID, Values: map[string]string{"identity": m.Generation}}
	boot, e := n.moverBootVersion()
	if e != nil || hash(boot) != m.Boot {
		return "unknown", ref, nil
	}
	input := m.Operation
	if m.Action == poolConvertAction {
		input = m.Profile
	}
	c, e := n.poolCheck(ctx, m.Action, m.Disk, m.Pool, input, false)
	if e != nil || c.ID.Generation != m.Generation {
		return "unknown", ref, nil
	}
	ref.Values = c.State
	finished, e := file(filepath.Join(dir, "exit"))
	if e == nil {
		code, err := strconv.Atoi(finished)
		if err != nil || code < 0 || code > 255 {
			return "unknown", ref, nil
		}
		terminal, readErr := file(filepath.Join(dir, "terminal"))
		ref.Values = map[string]string{"exit_code": finished, "operation": m.Operation, "filesystem": c.ID.FS, "pool": c.ID.Name, "identity": m.Generation}
		if code != 0 {
			ref.Values["state"] = "failed"
			return "failed", ref, nil
		}
		if readErr != nil {
			return "unknown", ref, nil
		}
		if m.Program == btrfsProgram && m.Operation == "balance" {
			// Older supervisors saved only an idle filesystem observation.
			// A pending receipt cannot infer this worker's outcome from that.
			if terminal != "balance-output" {
				return "unknown", ref, nil
			}
			output, err := file(filepath.Join(dir, "balance-output"))
			if err != nil {
				return "unknown", ref, nil
			}
			terminal = balanceWorkerTerminal(output)
			if terminal == "paused" {
				ref.Values["state"] = terminal
				return "unknown", ref, nil
			}
		}
		switch terminal {
		case "finished":
			if m.Action == poolConvertAction {
				raw, err := file(filepath.Join(dir, "profiles"))
				data, meta, ok := btrfsProfiles(raw)
				if err != nil || !ok {
					return "unknown", ref, nil
				}
				ref.Values["requested_profile"] = m.Profile
				ref.Values["data_profiles"] = strings.Join(data, ",")
				ref.Values["metadata_profiles"] = strings.Join(meta, ",")
				p := btrfsConversions[m.Profile]
				if !slices.Equal(data, []string{p.data}) || !slices.Equal(meta, []string{p.metadata}) {
					ref.Values["state"] = "profile_mismatch"
					return "failed", ref, nil
				}
			}
			ref.Values["state"] = "finished"
			return "succeeded", ref, nil
		case "aborted", "errors":
			ref.Values["state"] = terminal
			return "failed", ref, nil
		default:
			return "unknown", ref, nil
		}
	}
	if !os.IsNotExist(e) {
		return "unknown", ref, e
	}
	pid, e := file(filepath.Join(dir, "pid"))
	if e != nil || !validMoverPID(pid) {
		return "unknown", ref, nil
	}
	proc := n.procRoot
	if proc == "" {
		proc = "/proc"
	}
	cmdline, e := os.ReadFile(filepath.Join(proc, pid, "cmdline"))
	if e != nil {
		return "unknown", ref, nil
	}
	args := strings.Split(strings.TrimSuffix(string(cmdline), "\x00"), "\x00")
	if slices.Equal(args, append([]string{m.Program}, m.Arguments...)) && (c.State["state"] == "running" || c.State["state"] == "paused") {
		ref.Values["pid"] = pid
		return "running", ref, nil
	}
	return "unknown", ref, nil
}
