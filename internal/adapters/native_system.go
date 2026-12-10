package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/lrvy/unraid-cli/internal/disk"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type NativeSystem struct {
	nativeHost
	Notifier
}
type NativeNotifier struct{}

func (NativeNotifier) Send(ctx context.Context, message string) (Reference, error) {
	if e := authorize(ctx, "system.notifications.send", "host"); e != nil {
		return Reference{}, e
	}
	if _, e := bootVersion(); e != nil {
		return Reference{}, e
	}
	event := "unraid-agent-" + disk.ID()
	_, e := command(ctx, "/usr/local/emhttp/webGui/scripts/notify", "-e", event, "-s", "Agent notification", "-d", message, "-i", "normal")
	if e != nil {
		return Reference{}, e
	}
	return Reference{Ref: event}, nil
}
func (NativeSystem) Info(context.Context) (HostInfo, error) {
	h, e := os.Hostname()
	if e != nil {
		return HostInfo{}, e
	}
	b, e := file("/proc/uptime")
	f := strings.Fields(b)
	if e != nil || len(f) == 0 {
		return HostInfo{}, errTarget
	}
	u, e := strconv.ParseFloat(f[0], 64)
	return HostInfo{Hostname: h, Uptime: int64(u)}, e
}
func (NativeSystem) Time(context.Context) (Clock, error) { return Clock{time.Now().UTC()}, nil }
func (n NativeSystem) SetTime(ctx context.Context, t time.Time) (Reference, error) {
	if e := authorize(ctx, "system.time.set", "host"); e != nil {
		return Reference{}, e
	}
	if _, e := n.Version(ctx, "host"); e != nil {
		return Reference{}, e
	}
	if _, e := command(ctx, "/bin/date", "-s", t.Format(time.RFC3339)); e != nil {
		return Reference{}, e
	}
	now := time.Now().UTC()
	if now.Sub(t).Abs() > 3*time.Second {
		return Reference{}, errTarget
	}
	return Reference{Ref: now.Format(time.RFC3339)}, nil
}
func (NativeSystem) Notifications(context.Context) (List[string], error) {
	out := List[string]{[]string{}}
	entries, e := os.ReadDir("/var/local/emhttp/notifications/unread")
	if os.IsNotExist(e) {
		return out, nil
	}
	for _, f := range entries {
		if f.Type().IsRegular() {
			out.Items = append(out.Items, f.Name())
		}
	}
	return out, e
}
func (NativeSystem) Diagnostics(context.Context) (Diagnostic, error) {
	report := map[string]string{}
	for _, p := range []string{"/etc/unraid-version", "/proc/loadavg", "/proc/uptime", "/proc/meminfo"} {
		v, e := file(p)
		if e != nil {
			return Diagnostic{}, e
		}
		report[filepath.Base(p)] = v
	}
	b, e := json.MarshalIndent(report, "", "  ")
	return Diagnostic{fmt.Sprintf("diagnostics-%s.json", time.Now().UTC().Format("20060102")), b}, e
}
