package adapters

import (
	"context"
	"errors"
	"io/fs"
	"math"
	"regexp"
	"runtime"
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

// Resources samples /proc/stat twice to report CPU utilization, plus load
// average and memory/swap from /proc/loadavg and /proc/meminfo.
func (n NativeSystem) Resources(ctx context.Context) (SystemResources, error) {
	first, err := n.cpuStat()
	if err != nil {
		return SystemResources{}, err
	}
	select {
	case <-time.After(100 * time.Millisecond):
	case <-ctx.Done():
		return SystemResources{}, ctx.Err()
	}
	second, err := n.cpuStat()
	if err != nil {
		return SystemResources{}, err
	}
	out := SystemResources{Cores: runtime.NumCPU()}
	if second.total > first.total {
		total := float64(second.total - first.total)
		idle := float64(second.idle - first.idle)
		out.CPUPercent = math.Round((1-idle/total)*1000) / 10
	}
	if b, e := file(n.path("/proc/loadavg")); e == nil {
		f := strings.Fields(b)
		out.Load1 = floatAt(f, 0)
		out.Load5 = floatAt(f, 1)
		out.Load15 = floatAt(f, 2)
	}
	if b, e := file(n.path("/proc/meminfo")); e == nil {
		out.Memory = parseMeminfo(b)
	}
	return out, nil
}

type cpuSample struct{ idle, total uint64 }

func (n NativeSystem) cpuStat() (cpuSample, error) {
	b, e := file(n.path("/proc/stat"))
	if e != nil {
		return cpuSample{}, e
	}
	for _, line := range strings.Split(b, "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)[1:]
		if len(fields) < 4 {
			return cpuSample{}, errTarget
		}
		vals := make([]uint64, 0, len(fields))
		for _, f := range fields {
			v, e := strconv.ParseUint(f, 10, 64)
			if e != nil {
				return cpuSample{}, errTarget
			}
			vals = append(vals, v)
		}
		var total uint64
		for _, v := range vals {
			total += v
		}
		idle := vals[3]
		if len(vals) > 4 {
			idle += vals[4]
		}
		return cpuSample{idle: idle, total: total}, nil
	}
	return cpuSample{}, errTarget
}

func floatAt(f []string, i int) float64 {
	if i >= len(f) {
		return 0
	}
	v, _ := strconv.ParseFloat(f[i], 64)
	return v
}

func parseMeminfo(b string) MemoryUsage {
	kv := map[string]uint64{}
	for _, line := range strings.Split(b, "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		f := strings.Fields(parts[1])
		if len(f) == 0 {
			continue
		}
		v, e := strconv.ParseUint(f[0], 10, 64)
		if e != nil {
			continue
		}
		if len(f) > 1 && f[1] == "kB" {
			v *= 1024
		}
		kv[parts[0]] = v
	}
	m := MemoryUsage{
		TotalBytes:     kv["MemTotal"],
		FreeBytes:      kv["MemFree"],
		CachedBytes:    kv["Cached"] + kv["SReclaimable"],
		SwapTotalBytes: kv["SwapTotal"],
	}
	avail, ok := kv["MemAvailable"]
	if !ok {
		avail = kv["MemFree"] + kv["Buffers"] + kv["Cached"]
	}
	m.AvailableBytes = avail
	if m.TotalBytes > avail {
		m.UsedBytes = m.TotalBytes - avail
	}
	if kv["SwapTotal"] > kv["SwapFree"] {
		m.SwapUsedBytes = kv["SwapTotal"] - kv["SwapFree"]
	}
	return m
}
