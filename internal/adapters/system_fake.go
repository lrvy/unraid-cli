package adapters

import (
	"context"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
	"maps"
	"slices"
	"strings"
)

func (f FakeSystem) SafeMode(ctx context.Context) (string, error) {
	defer f.locked("safeMode")()
	if f.SystemBootSafe {
		return "yes", nil
	}
	return "no", nil
}
func (f FakeSystem) BootFingerprint(ctx context.Context) (string, error) {
	defer f.locked("bootFingerprint")()
	return "boot:" + hash(f.SystemBootID), nil
}
func (f FakeSystem) SystemVersion(ctx context.Context, action, key string, v map[string]string) (string, error) {
	defer f.locked("version")()
	if action == "system.tasks.clear" || action == "system.tasks.cancel" || action == "system.tasks.dismiss" {
		t, ok := f.SystemTasks[strings.TrimPrefix(key, "task:")]
		if !ok || ((action == "system.tasks.cancel") != (t.Status == "queued" || t.Status == "running" || t.Status == "aborting")) {
			return "", errTarget
		}
		return hash(t.ID + t.Status), nil
	}
	if key != "host" {
		id, ok := strings.CutPrefix(key, "notification:")
		if !ok || !slices.Contains(f.Messages, id) && !slices.Contains(f.ArchivedMessages, id) {
			return "", errTarget
		}
		return hash(id + f.Versions[key]), nil
	}
	if (action == "system.shutdown" || action == "system.reboot" || action == "system.identification.update") && f.ArrayState["mdState"] != "STOPPED" {
		return "", ErrNotApplied
	}
	if action == "system.logs.delete" {
		if _, ok := f.SystemLogs[v["file"]]; !ok {
			return "", errTarget
		}
	}
	return f.Versions["host"], nil
}
func (f FakeSystem) NotificationRecords(ctx context.Context, id, state string) (NotificationList, error) {
	defer f.locked("notifications")()
	names := f.Messages
	if state == "archive" {
		names = f.ArchivedMessages
	}
	list, e := pick(names, id)
	out := NotificationList{Items: list.Items, Records: []Notification{}}
	for _, n := range list.Items {
		out.Records = append(out.Records, Notification{n, state, map[string]string{"event": n, "show": map[bool]string{true: "0", false: "1"}[f.HiddenMessages[n]]}})
	}
	return out, e
}
func (f FakeSystem) Logs(ctx context.Context) (List[SystemLog], error) {
	defer f.locked("logs")()
	out := List[SystemLog]{Items: []SystemLog{}}
	for _, k := range slices.Sorted(maps.Keys(f.SystemLogs)) {
		if strings.Contains(k, "/") {
			out.Items = append(out.Items, SystemLog{k, int64(len(f.SystemLogs[k]))})
		}
	}
	return out, nil
}
func (f FakeSystem) Log(ctx context.Context, name string) (SystemLogText, error) {
	defer f.locked("log")()
	s, ok := f.SystemLogs[name]
	if !ok {
		return SystemLogText{}, errTarget
	}
	return SystemLogText{name, s, false}, nil
}
func (f FakeSystem) Manage(ctx context.Context, action, key string, v map[string]string) (Reference, error) {
	if e := authorize(ctx, action, key); e != nil {
		return Reference{}, e
	}
	if _, e := f.SystemVersion(ctx, action, key, v); e != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.locked(action)()
	id := strings.TrimPrefix(key, "notification:")
	switch action {
	case "system.tasks.cancel", "system.tasks.dismiss", "system.tasks.clear":
		id := strings.TrimPrefix(key, "task:")
		t := f.SystemTasks[id]
		if f.Fail[key] {
			return Reference{}, ErrNotApplied
		}
		if action == "system.tasks.clear" || action == "system.tasks.dismiss" || t.Status == "queued" {
			delete(f.SystemTasks, id)
			return Reference{Ref: id + ":absent"}, nil
		}
		t.Status = "aborting"
		t.AbortRequested = 1
		f.SystemTasks[id] = t
		return Reference{Ref: id + ":aborting"}, ErrSystemTaskPending
	case "system.notifications.hide":
		if !slices.Contains(f.Messages, id) {
			return Reference{}, ErrNotApplied
		}
		if f.HiddenMessages == nil {
			f.HiddenMessages = map[string]bool{}
		}
		f.HiddenMessages[id] = true
	case "system.notifications.archive", "system.notifications.delete":
		f.Messages = slices.DeleteFunc(f.Messages, func(s string) bool { return s == id })
		if action == "system.notifications.archive" {
			if !slices.Contains(f.ArchivedMessages, id) {
				f.ArchivedMessages = append(f.ArchivedMessages, id)
			}
		} else {
			f.ArchivedMessages = slices.DeleteFunc(f.ArchivedMessages, func(s string) bool { return s == id })
		}
	case "system.logs.delete":
		delete(f.SystemLogs, v["file"])
	case "system.reboot", "system.shutdown":
		f.RequestedPower = strings.TrimPrefix(action, "system.")
		ref := "boot:" + hash(f.SystemBootID)
		if mode := v["safe_mode"]; mode != "" {
			ref += ";safe=" + mode
		}
		return Reference{Ref: ref}, ErrPowerObservation
	default:
		if key != "host" || !catalog.SystemSettingsValid(action, v) {
			return Reference{}, ErrNotApplied
		}
		if f.SystemSettings == nil {
			f.SystemSettings = map[string]map[string]string{}
		}
		if f.SystemSettings[action] == nil {
			f.SystemSettings[action] = map[string]string{}
		}
		maps.Copy(f.SystemSettings[action], v)
	}
	f.Versions[key] = disk.ID()
	return Reference{Ref: f.Versions[key]}, nil
}
