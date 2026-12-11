package adapters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

type fsCheckTask struct {
	Run, Mode, Boot string
	Status          string            `json:",omitempty"`
	Values          map[string]string `json:",omitempty"`
	Device          diskCheckDevice
}

func fsTaskFile(state, run string) string {
	return filepath.Join(state, "native-tasks", "fscheck", run+".json")
}
func (n NativeStorage) fsLogLink(run string) string {
	return n.adminPath("/var/lib/check/.unraid-cli-log-" + run)
}
func (n NativeStorage) lastCheck(id string) string {
	return n.adminPath("/var/lib/check/.unraid-cli-check-" + hash(id) + ".json")
}

func (n NativeStorage) validRepairSource(d diskCheckDevice) bool {
	var t fsCheckTask
	if disk.Load(n.lastCheck(d.Disk), &t) != nil || !moverRunID.MatchString(t.Run) || t.Device != d || t.Mode != "check" {
		return false
	}
	boot, e := n.moverBootVersion()
	if e != nil || hash(boot) != t.Boot {
		return false
	}
	cur, e := os.Lstat(n.checkLog(d.Disk))
	link, le := os.Lstat(n.fsLogLink(t.Run))
	return e == nil && le == nil && cur.Mode().IsRegular() && os.SameFile(cur, link)
}

func (n NativeStorage) ChangeFSCheck(ctx context.Context, action, id, mode, state, run, expected string) (string, Reference, error) {
	if authorize(ctx, action, "disk:"+id) != nil || !moverRunID.MatchString(run) {
		return "failed", Reference{}, ErrNotApplied
	}
	p, e := n.fsCheckPlan(ctx, action, id, mode)
	if e != nil || storageDigest(p) != expected {
		return "failed", Reference{}, ErrNotApplied
	}
	if action == fsCheckCancel {
		return n.cancelFSCheck(ctx, p, run)
	}
	if mode == "" {
		mode = "check"
	}
	boot, e := n.moverBootVersion()
	if e != nil || boot == "" {
		return "failed", Reference{}, ErrNotApplied
	}
	var previous fsCheckTask
	if disk.Load(n.lastCheck(id), &previous) == nil && moverRunID.MatchString(previous.Run) && previous.Device.Disk == id && previous.Run != run {
		// Capture this invocation's native exit before the wrapper rotates its log.
		_, _, _ = n.ObserveFSCheck(ctx, state, previous.Run)
	}
	task := fsCheckTask{Run: run, Mode: mode, Boot: hash(boot), Device: p.Device}
	path := fsTaskFile(state, run)
	if _, e = os.Lstat(path); !errors.Is(e, os.ErrNotExist) {
		return "failed", Reference{}, ErrNotApplied
	}
	if e = disk.Save(path, task); e != nil {
		return "failed", Reference{}, ErrNotApplied
	}
	log := n.checkLog(id)
	// Holding the old file prevents inode reuse when check.source removes it.
	var old os.FileInfo
	prior, e := os.Lstat(log)
	if e == nil {
		if !prior.Mode().IsRegular() {
			return "failed", Reference{}, ErrNotApplied
		}
		fd, err := os.Open(log)
		if err != nil {
			return "failed", Reference{}, ErrNotApplied
		}
		defer fd.Close()
		old, e = fd.Stat()
		if e != nil || !os.SameFile(old, prior) {
			return "failed", Reference{}, ErrNotApplied
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return "failed", Reference{}, ErrNotApplied
	}
	// State capture may involve a prior run. Revalidate the selected unmounted
	// filesystem and absence of competing workers immediately before dispatch.
	again, err := n.fsCheckPlan(ctx, action, id, p.Mode)
	if err != nil || p != again {
		return "failed", Reference{}, ErrNotApplied
	}
	flags, _ := checkFlags(p.Device.FS, mode)
	script := fsScripts + diskCheckPrograms[p.Device.FS].Script
	if _, e = n.tool.run(ctx, script, "start", p.Device.Node, id, flags); e != nil {
		return "unknown", Reference{Ref: run}, e
	}
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		now, e := os.Lstat(log)
		if e == nil && now.Mode().IsRegular() && (old == nil || !os.SameFile(old, now)) {
			if e = os.Link(log, n.fsLogLink(run)); e != nil {
				return "unknown", Reference{Ref: run}, e
			}
			if e = disk.Save(n.lastCheck(id), task); e != nil {
				return "unknown", Reference{Ref: run}, e
			}
			if moverRunID.MatchString(previous.Run) && previous.Device.Disk == id && previous.Run != run {
				_ = os.Remove(n.fsLogLink(previous.Run))
			}
			for {
				status, ref, err := n.ObserveFSCheck(ctx, state, run)
				if status != "unknown" || err != nil {
					return status, ref, err
				}
				select {
				case <-ctx.Done():
					return "unknown", Reference{Ref: run}, ctx.Err()
				case <-timer.C:
					return "unknown", Reference{Ref: run}, nil
				case <-ticker.C:
				}
			}
		}
		select {
		case <-ctx.Done():
			return "unknown", Reference{Ref: run}, ctx.Err()
		case <-timer.C:
			return "unknown", Reference{Ref: run}, nil
		case <-ticker.C:
		}
	}
}

func (n NativeStorage) cancelFSCheck(ctx context.Context, p diskCheckPlan, run string) (string, Reference, error) {
	open := n.fsCheckOpen
	if open == nil {
		open = openShareJobProcess
	}
	process, e := open(p.Worker.PID)
	if e != nil {
		return "failed", Reference{}, ErrNotApplied
	}
	defer process.close()
	again, e := n.fsCheckPlan(ctx, fsCheckCancel, p.Device.Disk, "")
	if e != nil || p != again || ctx.Err() != nil {
		return "failed", Reference{}, ErrNotApplied
	}
	if e = process.terminate(); e != nil {
		return "unknown", Reference{}, e
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		gone, err := process.exited()
		if err != nil {
			return "unknown", Reference{}, err
		}
		if gone {
			d, err := n.fsCheckDevice(ctx, p.Device.Disk)
			if err != nil || d != p.Device {
				return "unknown", Reference{}, errTarget
			}
			w, err := n.fsCheckWorker(d)
			exit, xe := readCheckExit(n.checkLog(d.Disk) + ".exit")
			interrupted := exit == "143" || (d.FS == "ext2" || d.FS == "ext3" || d.FS == "ext4") && exit == "32"
			if err == nil && w.PID == 0 && xe == nil && interrupted {
				return "succeeded", Reference{Ref: run, Values: map[string]string{"disk_id": d.Disk, "filesystem": d.FS, "fs_status": d.FSStatus, "state": "cancelled", "exit_code": exit, "identity": d.Generation}}, nil
			}
		}
		select {
		case <-ctx.Done():
			return "unknown", Reference{}, ctx.Err()
		case <-timer.C:
			return "unknown", Reference{}, nil
		case <-ticker.C:
		}
	}
}

func (n NativeStorage) ObserveFSCheck(ctx context.Context, state, run string) (string, Reference, error) {
	if !moverRunID.MatchString(run) {
		return "unknown", Reference{}, errTarget
	}
	var t fsCheckTask
	if disk.Load(fsTaskFile(state, run), &t) != nil || t.Run != run || authorize(ctx, fsCheckStart, "disk:"+t.Device.Disk) != nil {
		return "unknown", Reference{}, errTarget
	}
	if (t.Status == "succeeded" || t.Status == "failed") && t.Values["identity"] == t.Device.Generation && t.Values["disk_id"] == t.Device.Disk && t.Values["exit_code"] != "" {
		return t.Status, Reference{Ref: run, Values: t.Values}, nil
	}
	ref := Reference{Ref: run, Values: map[string]string{"disk_id": t.Device.Disk, "filesystem": t.Device.FS, "fs_status": t.Device.FSStatus, "identity": t.Device.Generation, "mode": t.Mode}}
	boot, e := n.moverBootVersion()
	if e != nil || hash(boot) != t.Boot {
		return "unknown", ref, nil
	}
	d, e := n.fsCheckDevice(ctx, t.Device.Disk)
	if e != nil || d != t.Device {
		return "unknown", ref, nil
	}
	log := n.checkLog(d.Disk)
	linked, e := os.Lstat(n.fsLogLink(run))
	current, ce := os.Lstat(log)
	if e != nil || ce != nil || !linked.Mode().IsRegular() || !os.SameFile(linked, current) {
		return "unknown", ref, nil
	}
	worker, e := n.fsCheckWorker(d)
	if e != nil {
		return "unknown", ref, nil
	}
	if worker.PID > 0 {
		if worker.Mode != t.Mode {
			return "unknown", ref, nil
		}
		ref.Values["state"] = "running"
		return "running", ref, nil
	}
	exit, e := readCheckExit(log + ".exit")
	if e != nil || exit == "" {
		return "unknown", ref, nil
	}
	fd, e := os.Open(n.fsLogLink(run))
	if e != nil {
		return "unknown", ref, e
	}
	defer fd.Close()
	st, e := fd.Stat()
	if e != nil || !os.SameFile(linked, st) {
		return "unknown", ref, nil
	}
	// A bounded tail fingerprint records the checker log without exposing its contents.
	size := st.Size()
	h := sha256.New()
	if _, e = io.Copy(h, io.NewSectionReader(fd, max(int64(0), size-(64<<10)), min(size, int64(64<<10)))); e != nil {
		return "unknown", ref, e
	}
	current, e = os.Lstat(log)
	if e != nil || !os.SameFile(linked, current) {
		return "unknown", ref, nil
	}
	ref.Values["exit_code"] = exit
	ref.Values["log_bytes"] = strconv.FormatInt(size, 10)
	ref.Values["log_tail_sha256"] = hex.EncodeToString(h.Sum(nil))
	success := exit == "0"
	if t.Mode == "repair" || t.Mode == "zero_log" {
		success = success || d.FS == "xfs" && exit == "4" || (d.FS == "ext2" || d.FS == "ext3" || d.FS == "ext4" || d.FS == "exfat" || d.FS == "reiserfs") && exit == "1"
	}
	t.Status, ref.Values["state"] = "succeeded", "finished"
	if !success {
		t.Status, ref.Values["state"] = "failed", "checker_reported_error"
	}
	t.Values = ref.Values
	if err := disk.Save(fsTaskFile(state, run), t); err != nil {
		return "unknown", ref, err
	}
	return t.Status, ref, nil
}
