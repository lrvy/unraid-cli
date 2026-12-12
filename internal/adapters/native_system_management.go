package adapters

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

type Notification struct {
	ID     string            `json:"id"`
	State  string            `json:"state"`
	Values map[string]string `json:"values"`
}
type NotificationList struct {
	Items   []string       `json:"items"`
	Records []Notification `json:"records"`
}
type SystemLog struct {
	File string `json:"file"`
	Size int64  `json:"size"`
}
type SystemLogText struct {
	File      string `json:"file"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

var ErrPowerObservation = errors.New("power request dispatched, awaiting independent observation")

func (n NativeSystem) BootFingerprint(ctx context.Context) (string, error) {
	b, e := systemFile(n.path("/proc/sys/kernel/random/boot_id"), 4096)
	if e != nil || len(bytes.TrimSpace(b)) == 0 {
		return "", errTarget
	}
	return "boot:" + disk.Hash(bytes.TrimSpace(b)), ctx.Err()
}

func (n NativeSystem) SafeMode(ctx context.Context) (string, error) {
	b, e := systemFile(n.path(systemVar), 1<<20)
	if e != nil {
		return "", e
	}
	m := parseINI(string(b))[""]["safeMode"]
	if m != "yes" && m != "no" {
		return "", errTarget
	}
	return m, ctx.Err()
}
func (n NativeSystem) bootMarker() (bool, error) {
	st, e := os.Lstat(n.path("/boot/unraidsafemode"))
	if errors.Is(e, fs.ErrNotExist) {
		return false, nil
	}
	if e != nil || !st.Mode().IsRegular() {
		return false, errTarget
	}
	return true, nil
}

type SystemManagement interface {
	Tasks(context.Context, string) (List[SystemTask], error)
	TaskLog(context.Context, string) (SystemLogText, error)
	TaskCancelled(context.Context, string) (bool, error)
	SafeMode(context.Context) (string, error)
	ManageSecret(context.Context, string, map[string]string, string) (Reference, error)
	BootFingerprint(context.Context) (string, error)
	SystemVersion(context.Context, string, string, map[string]string) (string, error)
	Manage(context.Context, string, string, map[string]string) (Reference, error)
	NotificationRecords(context.Context, string, string) (NotificationList, error)
	Logs(context.Context) (List[SystemLog], error)
	Log(context.Context, string) (SystemLogText, error)
}

const dynamixCFG = "/boot/config/plugins/dynamix/dynamix.cfg"
const systemVar = "/var/local/emhttp/var.ini"
const notificationTool = "/usr/local/emhttp/webGui/scripts/notify"

var notificationID = regexp.MustCompile(catalog.NotificationIDPattern)
var syslogDownload = regexp.MustCompile(catalog.SyslogDownloadPattern)

func (n NativeSystem) path(p string) string {
	if n.root == "" {
		return p
	}
	return filepath.Join(n.root, p)
}

// Distinguish absence from symlinks, unreadable files and directories.
func systemFile(path string, max int64) ([]byte, error) {
	st, e := os.Lstat(path)
	if e != nil {
		return nil, e
	}
	if !st.Mode().IsRegular() || st.Size() > max {
		return nil, errTarget
	}
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	actual, e := f.Stat()
	if e != nil || !os.SameFile(st, actual) {
		return nil, errTarget
	}
	b, e := io.ReadAll(io.LimitReader(f, max+1))
	if int64(len(b)) > max {
		return nil, errTarget
	}
	return b, e
}
func (n NativeSystem) getConfig(path string) ([]byte, error) {
	b, e := systemFile(n.path(path), 1<<20)
	if errors.Is(e, fs.ErrNotExist) {
		return nil, nil
	}
	return b, e
}

// Native helpers and services may read these files under a different UID.
func (n NativeSystem) writeSettingsFile(path string, before, next []byte, containsNewSecret bool) error {
	current, err := n.getConfig(path)
	if err != nil || (current == nil) != (before == nil) || !bytes.Equal(current, before) {
		return ErrNotApplied
	}
	if !containsNewSecret && bytes.Equal(before, next) {
		return nil
	}
	dst := n.path(path)
	if current == nil {
		if containsNewSecret {
			return disk.WriteOwned(dst, next, 0600, os.Geteuid(), os.Getegid())
		}
		return disk.Write(dst, next)
	}
	info, err := os.Lstat(dst)
	if err != nil || !info.Mode().IsRegular() {
		return ErrNotApplied
	}
	owner := info.Sys().(*syscall.Stat_t)
	mode := info.Mode().Perm()
	if containsNewSecret {
		if bytes.Equal(before, next) && mode&0077 == 0 {
			return nil
		}
		mode &= 0600
	}
	return disk.WriteOwned(dst, next, mode, int(owner.Uid), int(owner.Gid))
}

func (n NativeSystem) SystemVersion(ctx context.Context, action, key string, v map[string]string) (string, error) {
	if strings.HasPrefix(action, "system.notifications.") && (action == "system.notifications.archive" || action == "system.notifications.delete" || action == "system.notifications.hide") {
		return n.notificationVersion(key)
	}
	if action == "system.tasks.clear" || action == "system.tasks.cancel" || action == "system.tasks.dismiss" {
		id, ok := strings.CutPrefix(key, "task:")
		if !ok {
			return "", errTarget
		}
		t, b, e := n.taskRecord(id)
		if e != nil {
			return "", e
		}
		if (action == "system.tasks.cancel") != (t.Status == "running" || t.Status == "aborting" || t.Status == "queued") {
			return "", ErrNotApplied
		}
		return disk.Hash(b), nil
	}
	if key != "host" {
		return "", errTarget
	}
	switch action {
	case "system.logs.delete":
		if !syslogDownload.MatchString(v["file"]) {
			return "", errTarget
		}
		b, e := systemFile(n.path("/usr/local/emhttp/"+v["file"]), 64<<20)
		return disk.Hash(b), e
	case "system.time.set", "system.reboot", "system.shutdown", "system.identification.update", "system.time.settings.update":
		b, e := systemFile(n.path(systemVar), 1<<20)
		if e != nil {
			return "", e
		}
		state := parseINI(string(b))[""]
		if action == "system.time.set" && state["USE_NTP"] != "no" {
			return "", ErrNotApplied
		}
		if (action == "system.reboot" || action == "system.shutdown" || action == "system.identification.update") && (state["fsState"] != "Stopped" || state["mdState"] != "STOPPED") {
			return "", ErrNotApplied
		}
		boot, e := systemFile(n.path("/proc/sys/kernel/random/boot_id"), 4096)
		if e != nil || len(bytes.TrimSpace(boot)) == 0 {
			return "", errTarget
		}
		var clockCfg []byte
		if action == "system.time.settings.update" || action == "system.time.set" {
			clockCfg, e = n.getConfig(dynamixCFG)
			if e != nil {
				return "", e
			}
			if action == "system.time.set" && parseINI(string(clockCfg))["PTP"]["SYNC"] == "yes" {
				return "", ErrNotApplied
			}
		}
		marker := ""
		if action == "system.reboot" {
			present, e := n.bootMarker()
			if e != nil {
				return "", e
			}
			if present {
				marker = "safe"
			}
		}
		return hash(strings.Join([]string{string(boot), marker, string(clockCfg), state["fsState"], state["mdState"], state["USE_NTP"], state["timeZone"], state["NAME"], state["COMMENT"], state["SYS_MODEL"], state["NTP_SERVER1"], state["NTP_SERVER2"], state["NTP_SERVER3"], state["NTP_SERVER4"]}, "\x00")), nil
	case "system.notifications.agents.update":
		enabled, digest, e := n.agentState(v)
		if e != nil {
			return "", e
		}
		if v["credential_ref"] != "" {
			_, definition, e := n.notificationTemplate(v["agent"])
			if e != nil {
				return "", e
			}
			digest = hash(digest + "|" + definition)
		}
		if enabled {
			digest = "enabled:" + digest
		} else {
			digest = "disabled:" + digest
		}
		return digest, e
	default:
		spec, ok := systemConfig[action]
		if !ok {
			return "", errTarget
		}
		b, e := n.getConfig(spec.path)
		return hash(action + string(b)), e
	}
}
func (n NativeSystem) Manage(ctx context.Context, action, key string, v map[string]string) (Reference, error) {
	if e := authorize(ctx, action, key); e != nil {
		return Reference{}, e
	}
	if _, e := n.SystemVersion(ctx, action, key, v); e != nil {
		return Reference{}, ErrNotApplied
	}
	switch action {
	case "system.tasks.cancel", "system.tasks.dismiss", "system.tasks.clear":
		verb := strings.TrimPrefix(action, "system.tasks.")
		if verb == "clear" {
			verb = "dismiss"
		}
		return n.controlTask(ctx, strings.TrimPrefix(key, "task:"), verb)
	case "system.notifications.hide":
		return n.hideNotification(strings.TrimPrefix(key, "notification:"))
	case "system.notifications.archive", "system.notifications.delete":
		return n.changeNotification(ctx, strings.TrimPrefix(key, "notification:"), action == "system.notifications.archive")
	case "system.logs.delete":
		p := n.path("/usr/local/emhttp/" + v["file"])
		if e := os.Remove(p); e != nil {
			return Reference{}, e
		}
		if _, e := os.Lstat(p); !errors.Is(e, fs.ErrNotExist) {
			return Reference{}, errTarget
		}
		return Reference{Ref: v["file"]}, nil
	case "system.reboot", "system.shutdown":
		op := strings.TrimPrefix(action, "system.")
		if v["confirm"] != op {
			return Reference{}, ErrNotApplied
		}
		cmd := "/sbin/reboot"
		if op == "shutdown" {
			cmd = "/sbin/poweroff"
		}
		before, e := n.BootFingerprint(ctx)
		if e != nil {
			return Reference{}, ErrNotApplied
		}
		if mode, ok := v["safe_mode"]; ok {
			if op != "reboot" || (mode != "yes" && mode != "no") {
				return Reference{}, ErrNotApplied
			}
			present, e := n.bootMarker()
			if e != nil {
				return Reference{}, ErrNotApplied
			}
			if present != (mode == "yes") {
				if mode == "yes" {
					e = disk.Write(n.path("/boot/unraidsafemode"), nil)
				} else {
					e = os.Remove(n.path("/boot/unraidsafemode"))
				}
				if e != nil {
					return Reference{}, e
				}
			}
			present, e = n.bootMarker()
			if e != nil || present != (mode == "yes") {
				return Reference{}, errTarget
			}
			before += ";safe=" + mode
		}
		_, e = n.tool.run(ctx, cmd, "-n")
		if e != nil {
			return Reference{}, e
		}
		return Reference{Ref: before}, ErrPowerObservation
	default:
		if !catalog.SystemSettingsValid(action, v) {
			return Reference{}, ErrNotApplied
		}
		if v["credential_ref"] != "" {
			return Reference{}, ErrNotApplied
		}
		return n.updateSettings(ctx, action, v, "")
	}
}
