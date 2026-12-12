package adapters

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

func (n NativeSystem) notifyDir() (string, error) {
	b, e := n.getConfig(dynamixCFG)
	if e != nil {
		return "", e
	}
	p := parseINI(string(b))["notify"]["path"]
	switch p {
	case "", "/tmp/notifications":
		p = "/tmp/notifications"
	case "/boot/config/plugins/dynamix/notifications":
	default:
		return "", errTarget
	}
	base := n.path(p)
	// The temporary notification store lives directly beneath a sticky,
	// shared directory. Only the agent owner may control its subdirectories.
	for _, dir := range []string{base, filepath.Join(base, "archive"), filepath.Join(base, "unread")} {
		st, e := os.Lstat(dir)
		if errors.Is(e, fs.ErrNotExist) {
			continue
		}
		if e != nil || !st.IsDir() {
			return "", errTarget
		}
		raw, ok := st.Sys().(*syscall.Stat_t)
		if !ok || int(raw.Uid) != os.Geteuid() || (p == "/tmp/notifications" && st.Mode().Perm()&0022 != 0) {
			return "", errTarget
		}
	}
	return base, nil
}
func (n NativeSystem) NotificationRecords(ctx context.Context, id, state string) (NotificationList, error) {
	out := NotificationList{Items: []string{}, Records: []Notification{}}
	if (id != "" && !notificationID.MatchString(id)) || (state != "unread" && state != "archive") {
		return out, errTarget
	}
	base, e := n.notifyDir()
	if e != nil {
		return out, e
	}
	dir := filepath.Join(base, state)
	var names []string
	if id != "" {
		names = []string{id}
	} else {
		entries, e := os.ReadDir(dir)
		if errors.Is(e, fs.ErrNotExist) {
			return out, nil
		}
		if e != nil {
			return out, e
		}
		for _, d := range entries {
			if d.Type().IsRegular() && notificationID.MatchString(d.Name()) {
				names = append(names, d.Name())
			}
		}
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		b, err := systemFile(filepath.Join(dir, name), 1<<20)
		if err != nil {
			return out, err
		}
		fields := notificationFields(b)
		st, e := os.Lstat(filepath.Join(dir, name))
		if e != nil || !st.Mode().IsRegular() {
			return out, errTarget
		}
		fields["show"] = "1"
		if st.Mode().Perm() == 0400 {
			fields["show"] = "0"
		}
		out.Items = append(out.Items, name)
		out.Records = append(out.Records, Notification{name, state, fields})
	}
	return out, nil
}

var notificationUnescape = strings.NewReplacer(`\\`, `\`, `\"`, `"`)

func notificationFields(b []byte) map[string]string {
	fields := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || !slices.Contains([]string{"timestamp", "event", "subject", "description", "importance", "message", "link"}, k) {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = notificationUnescape.Replace(v[1 : len(v)-1])
		}
		fields[k] = v
	}
	return fields
}
func (n NativeSystem) notificationVersion(key string) (string, error) {
	id, ok := strings.CutPrefix(key, "notification:")
	if !ok || !notificationID.MatchString(id) {
		return "", errTarget
	}
	dir, e := n.notifyDir()
	if e != nil {
		return "", e
	}
	var parts []string
	found := false
	for _, s := range []string{"unread", "archive"} {
		b, e := systemFile(filepath.Join(dir, s, id), 1<<20)
		if errors.Is(e, fs.ErrNotExist) {
			parts = append(parts, "absent")
			continue
		}
		if e != nil {
			return "", e
		}
		found = true
		st, e := os.Lstat(filepath.Join(dir, s, id))
		if e != nil || !st.Mode().IsRegular() {
			return "", errTarget
		}
		parts = append(parts, st.Mode().String()+":"+hash(string(b)))
	}
	if !found {
		return "", errTarget
	}
	return hash(dir + "|" + strings.Join(parts, "|")), nil
}
func (n NativeSystem) changeNotification(ctx context.Context, id string, archive bool) (Reference, error) {
	dir, e := n.notifyDir()
	if e != nil {
		return Reference{}, e
	}
	unread := filepath.Join(dir, "unread", id)
	saved := filepath.Join(dir, "archive", id)
	if archive {
		before, e := systemFile(saved, 1<<20)
		if e != nil {
			return Reference{}, ErrNotApplied
		}
		if _, e := n.tool.run(ctx, notificationTool, "archive", id); e != nil {
			return Reference{}, e
		}
		after, e := systemFile(saved, 1<<20)
		if e != nil || !bytes.Equal(before, after) {
			return Reference{}, errTarget
		}
	} else {
		for _, p := range []string{unread, saved} {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return Reference{}, err
			}
		}
		if _, e := os.Lstat(saved); !errors.Is(e, fs.ErrNotExist) {
			return Reference{}, errTarget
		}
	}
	if _, e := os.Lstat(unread); !errors.Is(e, fs.ErrNotExist) {
		return Reference{}, errTarget
	}
	return Reference{Ref: id}, nil
}

func (n NativeSystem) hideNotification(id string) (Reference, error) {
	dir, e := n.notifyDir()
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	p := filepath.Join(dir, "unread", id)
	f, e := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() {
		return Reference{}, ErrNotApplied
	}
	if e = f.Chmod(0400); e != nil {
		return Reference{}, e
	}
	after, e := os.Lstat(p)
	if e != nil || !os.SameFile(st, after) || after.Mode().Perm() != 0400 {
		return Reference{}, errTarget
	}
	return Reference{Ref: id + ":hidden"}, nil
}
