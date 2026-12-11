package adapters

import (
	"context"
	"github.com/lrvy/unraid-cli/internal/disk"
	"maps"
	"net"
	"os"
	"regexp"
	"strings"
)

var systemPTPPort = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.-]{0,14}$")

const ptpdService = "/etc/rc.d/rc.ptpd"

func (n NativeSystem) clockSettings(ctx context.Context, settings map[string]string) (Reference, error) {
	basic := maps.Clone(settings)
	ntp, ptp := map[string]string{}, map[string]string{}
	for k, v := range settings {
		if name, ok := strings.CutPrefix(k, "PTP_"); ok {
			delete(basic, k)
			ptp[name] = v
		}
		if k == "NTP_POLL" {
			delete(basic, k)
			ntp["POLL"] = v
		}
	}
	b, e := n.getConfig(dynamixCFG)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	current := parseINI(string(b))["PTP"]
	if basic["USE_NTP"] == "no" && current["SYNC"] == "yes" {
		if ptp["SYNC"] == "yes" {
			return Reference{}, ErrNotApplied
		}
		ptp["SYNC"] = "no"
	}
	if ptp["SYNC"] == "yes" {
		if basic["USE_NTP"] == "no" {
			return Reference{}, ErrNotApplied
		}
		basic["USE_NTP"] = "yes"
	}
	if len(ptp) == 0 && len(ntp) == 0 {
		ref, e := n.emhttpSettings(ctx, "system.time.settings.update", basic)
		if e == nil {
			e = n.verifyClockService(ctx, basic, current["SYNC"] == "yes")
		}
		return ref, e
	}
	result := b
	if len(ntp) > 0 {
		result, e = patchSystemSection(result, "NTP", ntp)
		if e != nil {
			return Reference{}, ErrNotApplied
		}
	}
	if len(ptp) > 0 {
		result, e = patchSystemSection(result, "PTP", ptp)
		if e != nil {
			return Reference{}, ErrNotApplied
		}
		cfg := parseINI(string(result))["PTP"]
		if cfg["SYNC"] == "yes" {
			if !systemPTPPort.MatchString(cfg["PORT"]) {
				return Reference{}, ErrNotApplied
			}
			if _, e := os.Stat(n.path("/sys/class/net/" + cfg["PORT"])); e != nil {
				return Reference{}, ErrNotApplied
			}
			for _, k := range []string{"SERVER1", "SERVER2", "SERVER3", "SERVER4"} {
				v := cfg[k]
				if v == "" {
					continue
				}
				if cfg["MODE"] != "unicast" {
					return Reference{}, ErrNotApplied
				}
				switch cfg["TRANSPORT"] {
				case "L2":
					m, e := net.ParseMAC(v)
					if e != nil || len(m) != 6 {
						return Reference{}, ErrNotApplied
					}
				case "UDPv4":
					if net.ParseIP(v).To4() == nil {
						return Reference{}, ErrNotApplied
					}
				case "UDPv6":
					if ip := net.ParseIP(v); ip == nil || ip.To4() != nil {
						return Reference{}, ErrNotApplied
					}
				default:
					return Reference{}, ErrNotApplied
				}
			}
			if cfg["TRANSPORT"] != "UDPv4" && cfg["TRANSPORT"] != "UDPv6" && cfg["TRANSPORT"] != "L2" || cfg["MODE"] != "unicast" && cfg["MODE"] != "multicast" || cfg["CLOCK"] != "hardware" && cfg["CLOCK"] != "software" {
				return Reference{}, ErrNotApplied
			}
		}
	}
	if len(ntp) > 0 && len(basic) == 0 {
		live, e := systemFile(n.path(systemVar), 1<<20)
		if e != nil {
			return Reference{}, ErrNotApplied
		}
		if parseINI(string(live))[""]["USE_NTP"] == "yes" {
			basic["USE_NTP"] = "yes"
		}
	}
	if e := n.writeSettingsFile(dynamixCFG, b, result, false); e != nil {
		return Reference{}, e
	}
	if len(basic) > 0 {
		if _, e := n.emhttpSettings(ctx, "system.time.settings.update", basic); e != nil {
			return Reference{}, e
		}
	}
	if len(ptp) > 0 {
		want := parseINI(string(result))["PTP"]["SYNC"] == "yes"
		verb := "stop"
		if want {
			verb = "restart"
		}
		if _, e := n.tool.run(ctx, ptpdService, verb); e != nil {
			return Reference{}, e
		}
		observed, e := n.tool.run(ctx, ptpdService, "status")
		if want && (e != nil || !strings.Contains(observed, "is currently running.")) || !want && !strings.Contains(observed, "is not running.") {
			return Reference{}, errTarget
		}
	}
	if len(ntp) > 0 && basic["USE_NTP"] == "yes" && parseINI(string(result))["PTP"]["SYNC"] != "yes" {
		// emhttp restarts ntpd when the effective settings change. Observe
		// the native daemon and its generated polling interval, including
		// explicit reconfiguration when only the Dynamix poll option changed.
		if _, e := n.tool.run(ctx, "/etc/rc.d/rc.ntpd", "restart"); e != nil {
			return Reference{}, e
		}
		observed, e := n.tool.run(ctx, "/etc/rc.d/rc.ntpd", "status")
		if e != nil || !strings.Contains(observed, "is currently running.") {
			return Reference{}, errTarget
		}
		conf, e := systemFile(n.path("/etc/ntp.conf"), 1<<20)
		if e != nil {
			return Reference{}, e
		}
		poll := ntp["POLL"]
		if poll != "" && (!strings.Contains(string(conf), "minpoll "+poll) || !strings.Contains(string(conf), "maxpoll "+poll)) {
			return Reference{}, errTarget
		}
	}
	if e := n.verifyClockService(ctx, basic, parseINI(string(result))["PTP"]["SYNC"] == "yes"); e != nil {
		return Reference{}, e
	}
	actual, e := n.getConfig(dynamixCFG)
	if e != nil {
		return Reference{}, e
	}
	config := parseINI(string(actual))
	if !valuesMatch(config["PTP"], ptp) || !valuesMatch(config["NTP"], ntp) {
		return Reference{}, errTarget
	}
	return Reference{Ref: disk.Hash(actual)}, nil
}

func (n NativeSystem) verifyClockService(ctx context.Context, v map[string]string, ptp bool) error {
	enabled, changed := v["USE_NTP"]
	withPeers := false
	for k := range v {
		if strings.HasPrefix(k, "NTP_SERVER") {
			withPeers = true
			break
		}
	}
	if !changed && !withPeers {
		return nil
	}
	if !changed {
		b, e := systemFile(n.path(systemVar), 1<<20)
		if e != nil {
			return e
		}
		enabled = parseINI(string(b))[""]["USE_NTP"]
	}
	if enabled != "yes" && enabled != "no" {
		return errTarget
	}
	text, e := n.tool.run(ctx, "/etc/rc.d/rc.ntpd", "status")
	if enabled == "no" {
		if !strings.Contains(text, "is not running.") {
			return errTarget
		}
		return nil
	}
	if e != nil || !strings.Contains(text, "is currently running.") {
		return errTarget
	}
	if ptp || !withPeers {
		return nil
	}
	b, e := systemFile(n.path("/etc/ntp.conf"), 1<<20)
	if e != nil {
		return e
	}
	observed := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		words := strings.Fields(line)
		if len(words) > 1 && (words[0] == "server" || words[0] == "pool") {
			observed[words[1]] = true
		}
	}
	for k, peer := range v {
		if strings.HasPrefix(k, "NTP_SERVER") && peer != "" && !observed[peer] {
			return errTarget
		}
	}
	return nil
}
