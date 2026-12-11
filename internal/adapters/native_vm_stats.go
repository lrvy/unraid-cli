package adapters

import (
	"context"
	"regexp"
	"strconv"
	"strings"
)

func (n NativeVMs) autostart(ctx context.Context, id string) (bool, error) {
	out, e := n.tool.run(ctx, virsh, "dominfo", id)
	if e != nil {
		return false, e
	}
	// virsh runs with LC_ALL=C. Only these two fields identify the persistent setting.
	var uuid, flag string
	for line := range strings.SplitSeq(out, "\n") {
		k, v, _ := strings.Cut(line, ":")
		switch k {
		case "UUID":
			uuid = strings.TrimSpace(v)
		case "Autostart":
			flag = strings.TrimSpace(v)
		}
	}
	if uuid != id || (flag != "enable" && flag != "disable") {
		return false, errTarget
	}
	return flag == "enable", nil
}

func (n NativeVMs) AutostartVersion(ctx context.Context, key string) (string, error) {
	version, e := n.Version(ctx, key)
	if e != nil {
		return "", e
	}
	enabled, e := n.autostart(ctx, strings.TrimPrefix(key, "vm:"))
	if e != nil {
		return "", e
	}
	return hash(version + strconv.FormatBool(enabled)), nil
}

func (n NativeVMs) SetAutostart(ctx context.Context, id string, enabled bool) (Reference, error) {
	if e := authorize(ctx, "vm.autostart.update", "vm:"+id); e != nil {
		return Reference{}, e
	}
	if e := n.verifyDomain(ctx, id); e != nil {
		return Reference{}, ErrNotApplied
	}
	args := []string{"autostart", id}
	if !enabled {
		args = append(args, "--disable")
	}
	if _, e := n.tool.run(ctx, virsh, args...); e != nil {
		return Reference{}, e
	}
	actual, e := n.autostart(ctx, id)
	if e != nil || actual != enabled {
		return Reference{}, errTarget
	}
	return Reference{Ref: id + ":autostart=" + strconv.FormatBool(actual)}, nil
}

// Fields such as block.N.path can contain host paths. Return only decimal
// counters with known meanings and preserve 64-bit precision on the wire.
var vmCounter = regexp.MustCompile(`^(cpu\.(time|user|system)|balloon\.(current|maximum|rss|available|unused)|block\.[0-9]+\.(rd|wr)\.(bytes|reqs))$`)

func (n NativeVMs) Usage(ctx context.Context, id string) (Fields, error) {
	if e := n.verifyDomain(ctx, id); e != nil {
		return Fields{}, e
	}
	name, e := n.tool.run(ctx, virsh, "domname", id)
	if e != nil || name == "" {
		return Fields{}, errTarget
	}
	data, e := n.tool.run(ctx, virsh, "domstats", "--raw", "--state", "--cpu-total", "--balloon", "--block", id)
	if e != nil {
		return Fields{}, e
	}
	header, body, ok := strings.Cut(data, "\n")
	if !ok || header != "Domain: '"+name+"'" {
		return Fields{}, errTarget
	}
	out := Fields{Values: map[string]string{}}
	running := false
	for line := range strings.SplitSeq(body, "\n") {
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			return Fields{}, errTarget
		}
		if k == "state.state" {
			running = v == "1"
			continue
		}
		if !vmCounter.MatchString(k) {
			continue
		}
		if _, e := strconv.ParseUint(v, 10, 64); e != nil {
			return Fields{}, errTarget
		}
		out.Values[k] = v
	}
	if !running || len(out.Values) == 0 {
		return Fields{}, errTarget
	}
	return out, nil
}
