package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

const fsCheckStart = catalog.FSCheckStart
const fsCheckCancel = catalog.FSCheckCancel
const fsScripts = "/usr/local/emhttp/webGui/scripts/"

type diskCheckProgram struct {
	Script, Tool, Check, Repair string
	RepairCode                  int
}

var diskCheckPrograms = map[string]diskCheckProgram{
	"xfs":      {"xfs_check", "/sbin/xfs_repair", "-n", "-e", 1},
	"btrfs":    {"btrfs_check", "/sbin/btrfs", "--readonly", "--repair", 1},
	"reiserfs": {"reiserfs_check", "/sbin/reiserfsck", "--check", "--fix-fixable", 6},
	"ext2":     {"ext_check", "/sbin/e2fsck", "-v -n", "-v -p", 4},
	"ext3":     {"ext_check", "/sbin/e2fsck", "-v -n", "-v -p", 4},
	"ext4":     {"ext_check", "/sbin/e2fsck", "-v -n", "-v -p", 4},
	"exfat":    {"exfat_check", "/sbin/fsck.exfat", "-v -n", "-v -p", 4},
	"ntfs":     {"ntfs_check", "/bin/ntfsfix", "-n", "-d", -1},
}

type diskCheckDevice struct{ Disk, Slot, Node, FS, UUID, FSStatus, Generation string }
type diskCheckProcess struct {
	PID           int
	Started, Mode string
}
type diskCheckPlan struct {
	Action, Mode string
	Device       diskCheckDevice
	Worker       diskCheckProcess
	PriorExit    string
}

func checkFlags(fs, mode string) (string, bool) {
	p, ok := diskCheckPrograms[fs]
	if !ok {
		return "", false
	}
	switch mode {
	case "", "check":
		return p.Check, true
	case "repair":
		return p.Repair, true
	case "zero_log":
		return "-eL", fs == "xfs"
	}
	return "", false
}

func (n NativeStorage) fsCheckDevice(ctx context.Context, id string) (diskCheckDevice, error) {
	var d diskCheckDevice
	a, e := n.arrayStatus()
	if e != nil || a["fsState"] != "Started" || a["mdState"] != "STARTED" || a["startMode"] != "Maintenance" {
		return d, errTarget
	}
	rows, e := n.diskRecords()
	if e != nil {
		return d, e
	}
	r, e := matchDevice(rows, id)
	if e != nil || r["status"] != "DISK_OK" || r["idSb"] != "" && r["idSb"] != id || r["luksState"] != "" && r["luksState"] != "0" && r["luksState"] != "1" || r["bootPool"] == "yes" {
		return d, errTarget
	}
	for k, row := range rows {
		if row["id"] == id {
			d.Slot = k
		}
	}
	if !safe(d.Slot) || r["name"] != "" && r["name"] != d.Slot || r["fsStatus"] == "Mounted" {
		return d, errTarget
	}
	physical, e := n.physicalGeneration(id, r["device"])
	if e != nil {
		return d, e
	}
	node := r["deviceSb"]
	base := strings.TrimPrefix(node, "mapper/")
	if !safe(base) || strings.ContainsAny(base, " .") || strings.HasPrefix(node, "mapper/") != strings.HasPrefix(r["fsType"], "luks:") {
		return d, errTarget
	}
	var parent string
	switch r["type"] {
	case "Data":
		idx := strings.TrimPrefix(d.Slot, "disk")
		if !mdPoolSlot.MatchString(d.Slot) || r["idx"] != idx || base != "md"+idx && base != "md"+idx+"p1" {
			return d, errTarget
		}
		md, e := n.mdStatus(ctx)
		if e != nil || md["diskId."+idx] != id || md["mdState"] != "STARTED" {
			return d, errTarget
		}
	case "Cache":
		dev := r["device"]
		if base != dev+"1" && base != dev+"p1" {
			return d, errTarget
		}
		parent = "/dev/" + dev
	default:
		return d, errTarget
	}
	d.Disk, d.Node, d.FS = id, "/dev/"+node, strings.TrimPrefix(r["fsType"], "luks:")
	if _, ok := diskCheckPrograms[d.FS]; !ok {
		return d, errTarget
	}
	raw, e := n.tool.run(ctx, "/bin/lsblk", "--json", "--paths", "--output", "NAME,PKNAME,MAJ:MIN,FSTYPE,UUID,MOUNTPOINTS", d.Node)
	if e != nil {
		return d, e
	}
	var report struct {
		Nodes []struct {
			Name, PKName, FSType, UUID string
			DevNo                      string    `json:"maj:min"`
			Mounts                     []*string `json:"mountpoints"`
			Children                   []json.RawMessage
		} `json:"blockdevices"`
	}
	if json.Unmarshal([]byte(raw), &report) != nil || len(report.Nodes) != 1 {
		return d, errTarget
	}
	b := report.Nodes[0]
	if strings.HasPrefix(node, "mapper/") {
		parent = "/dev/" + base
	}
	if b.Name != d.Node || parent != "" && b.PKName != parent || b.FSType != d.FS || b.UUID == "" || !blockNumber.MatchString(b.DevNo) || b.Mounts == nil || len(b.Children) > 0 {
		return d, errTarget
	}
	for _, m := range b.Mounts {
		if m != nil && *m != "" {
			return d, errTarget
		}
	}
	mounts, e := file(n.adminPath("/proc/self/mountinfo"))
	if e != nil || mounts == "" {
		return d, errTarget
	}
	for line := range strings.SplitSeq(mounts, "\n") {
		f := strings.Fields(line)
		if len(f) < 6 || f[2] == b.DevNo {
			return d, errTarget
		}
	}
	if d.FS == "btrfs" {
		report, e := n.tool.run(ctx, btrfsProgram, "filesystem", "show", "--raw", d.Node)
		count := btrfsDeviceCount.FindStringSubmatch(report)
		uuid := poolFSID.FindStringSubmatch(report)
		if e != nil || len(count) != 2 || count[1] != "1" || len(uuid) != 2 || !strings.EqualFold(uuid[1], b.UUID) {
			return d, errTarget
		}
	}
	d.UUID, d.FSStatus = b.UUID, r["fsStatus"]
	d.Generation = storageDigest([]string{physical, d.Slot, d.Node, b.DevNo, d.FS, d.UUID})
	return d, nil
}

func (n NativeStorage) checkLog(id string) string {
	return n.adminPath("/var/lib/check/check.status." + id)
}
func (n NativeStorage) fsCheckPlan(ctx context.Context, action, id, mode string) (diskCheckPlan, error) {
	var p diskCheckPlan
	d, e := n.fsCheckDevice(ctx, id)
	if e != nil {
		return p, e
	}
	p.Device = d
	p.Action, p.Mode = action, mode
	if _, ok := checkFlags(d.FS, mode); !ok {
		return p, errTarget
	}
	p.Worker, e = n.fsCheckWorker(d)
	if e != nil {
		return p, e
	}
	p.PriorExit, e = readCheckExit(n.checkLog(id) + ".exit")
	if e != nil {
		return p, e
	}
	switch action {
	case fsCheckCancel:
		if p.Worker.PID == 0 || mode != "" || p.PriorExit != "" {
			return p, errTarget
		}
	case fsCheckStart:
		if p.Worker.PID != 0 {
			return p, errTarget
		}
		if (mode == "repair" || mode == "zero_log") && (p.PriorExit == "" || !n.validRepairSource(d)) {
			return p, errTarget
		}
		if mode == "repair" && diskCheckPrograms[d.FS].RepairCode >= 0 && strconv.Itoa(diskCheckPrograms[d.FS].RepairCode) != p.PriorExit || mode == "zero_log" && p.PriorExit != "2" {
			return p, errTarget
		}
	default:
		return p, errTarget
	}
	return p, nil
}

func readCheckExit(path string) (string, error) {
	st, e := os.Lstat(path)
	if errors.Is(e, os.ErrNotExist) {
		return "", nil
	}
	if e != nil || !st.Mode().IsRegular() || st.Size() > 5 {
		return "", errTarget
	}
	v, e := file(path)
	num, err := strconv.ParseUint(v, 10, 8)
	if e != nil || err != nil || strconv.Itoa(int(num)) != v {
		return "", errTarget
	}
	return v, nil
}
func (n NativeStorage) FSCheckVersion(ctx context.Context, action, id, mode string) (string, error) {
	if authorize(ctx, action, "disk:"+id) != nil {
		return "", errTarget
	}
	p, e := n.fsCheckPlan(ctx, action, id, mode)
	if e != nil {
		return "", e
	}
	return storageDigest(p), nil
}

func (n NativeStorage) fsCheckWorker(d diskCheckDevice) (diskCheckProcess, error) {
	var w diskCheckProcess
	proc := n.adminPath("/proc")
	entries, e := os.ReadDir(proc)
	if e != nil {
		return w, e
	}
	p := diskCheckPrograms[d.FS]
	wrapperPending := false
	for _, entry := range entries {
		pid, e := strconv.Atoi(entry.Name())
		if e != nil || pid <= 1 || !entry.IsDir() {
			continue
		}
		base := filepath.Join(proc, entry.Name())
		raw, e := os.ReadFile(filepath.Join(base, "cmdline"))
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return w, e
		}
		args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
		if len(args) >= 5 && filepath.Base(args[0]) == "bash" && args[1] == fsScripts+p.Script && args[2] == "start" && args[3] == d.Node && args[4] == d.Disk {
			wrapperPending = true
		}
		if len(args) < 2 || !slices.Contains(args[1:], d.Node) || filepath.Base(args[0]) != filepath.Base(p.Tool) {
			continue
		}
		target, e := os.Stat(n.adminPath(p.Tool))
		exe, xe := os.Stat(filepath.Join(base, "exe"))
		if e != nil || xe != nil || !os.SameFile(target, exe) {
			return w, errTarget
		}
		stat, e := file(filepath.Join(base, "stat"))
		split := strings.LastIndex(stat, ") ")
		if e != nil || split < 1 {
			return w, errTarget
		}
		fields := strings.Fields(stat[split+2:])
		if len(fields) < 20 || fields[0] == "Z" || !validMoverPID(fields[1]) {
			return w, errTarget
		}
		start, e := strconv.ParseUint(fields[19], 10, 64)
		if e != nil || start == 0 {
			return w, errTarget
		}
		parent, e := os.ReadFile(filepath.Join(proc, fields[1], "cmdline"))
		if e != nil {
			return w, e
		}
		pargs := strings.Split(strings.TrimSuffix(string(parent), "\x00"), "\x00")
		// Native check.source backgrounds the checker under its shell wrapper.
		// Bind both identities before allowing a signal to the worker.
		if len(pargs) != 6 || filepath.Base(pargs[0]) != "bash" || pargs[1] != fsScripts+p.Script || pargs[2] != "start" || pargs[3] != d.Node || pargs[4] != d.Disk {
			return w, errTarget
		}
		mode := ""
		for _, candidate := range []string{"check", "repair", "zero_log"} {
			flags, ok := checkFlags(d.FS, candidate)
			if ok && flags == pargs[5] {
				mode = candidate
				break
			}
		}
		want := []string{p.Tool}
		if d.FS == "btrfs" {
			want = append(want, "check")
		}
		if d.FS == "reiserfs" {
			want = append(want, "--yes", "--quiet")
		}
		want = append(want, strings.Fields(pargs[5])...)
		want = append(want, d.Node)
		if w.PID != 0 || mode == "" || !slices.Equal(want, args) {
			return w, errTarget
		}
		w = diskCheckProcess{PID: pid, Started: strconv.FormatUint(start, 10), Mode: mode}
	}
	if wrapperPending && w.PID == 0 {
		return w, errTarget
	}
	return w, nil
}
