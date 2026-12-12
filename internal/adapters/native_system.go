package adapters

import (
	"context"
	"errors"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type NativeSystem struct {
	encodePassword func(context.Context, string) (string, error)
	root           string
	tool           nativeTool
	now            func() time.Time
	nativeHost
	Notifier
}
type NativeNotifier struct{}

var eventRefPattern = regexp.MustCompile(`^unraid-agent-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func (NativeNotifier) Send(ctx context.Context, event, message string) (Reference, error) {
	if e := authorize(ctx, "system.notifications.send", "host"); e != nil {
		return Reference{}, ErrNotApplied
	}
	if _, e := bootVersion(); e != nil {
		return Reference{}, ErrNotApplied
	}
	if !eventRefPattern.MatchString(event) {
		return Reference{}, ErrNotApplied
	}
	_, e := command(ctx, "/usr/local/emhttp/webGui/scripts/notify", "-e", event, "-s", "Agent notification", "-d", message, "-i", "normal")
	if e != nil {
		return Reference{}, e
	}
	return Reference{Ref: event}, nil
}
func (n NativeSystem) Info(context.Context) (HostInfo, error) {
	h, e := file(n.path("/proc/sys/kernel/hostname"))
	if e != nil {
		return HostInfo{}, e
	}
	b, e := file(n.path("/proc/uptime"))
	f := strings.Fields(b)
	if e != nil || len(f) == 0 {
		return HostInfo{}, errTarget
	}
	u, e := strconv.ParseFloat(f[0], 64)
	if e != nil {
		return HostInfo{}, e
	}
	info := HostInfo{Hostname: h, Uptime: int64(u)}
	release, e := systemFile(n.path("/etc/unraid-version"), 1024)
	if errors.Is(e, fs.ErrNotExist) {
		return info, nil
	}
	if e != nil {
		return HostInfo{}, e
	}
	version := parseINI(string(release))[""]["version"]
	if !osReleaseNumber.MatchString(version) {
		return HostInfo{}, errTarget
	}
	info.UnraidVersion = version
	return info, nil
}
func (NativeSystem) Time(context.Context) (Clock, error) { return Clock{time.Now().UTC()}, nil }
func (n NativeSystem) SetTime(ctx context.Context, t time.Time) (Reference, error) {
	if e := authorize(ctx, "system.time.set", "host"); e != nil {
		return Reference{}, e
	}
	if _, e := n.SystemVersion(ctx, "system.time.set", "host", nil); e != nil {
		return Reference{}, ErrNotApplied
	}
	if _, e := n.tool.run(ctx, "/bin/date", "-s", t.Format(time.RFC3339Nano)); e != nil {
		return Reference{}, e
	}
	now := time.Now().UTC()
	if n.now != nil {
		now = n.now().UTC()
	}
	if now.Sub(t).Abs() > 3*time.Second {
		return Reference{}, errTarget
	}
	return Reference{Ref: now.Format(time.RFC3339)}, nil
}
func (n NativeSystem) Notifications(ctx context.Context) (List[string], error) {
	list, err := n.NotificationRecords(ctx, "", "unread")
	return List[string]{Items: list.Items}, err
}
