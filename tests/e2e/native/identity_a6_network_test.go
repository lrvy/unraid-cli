//go:build integration

package native_test

import (
	"net"
	"strings"
	"testing"
)

type a6Device struct {
	name      string
	flags     net.Flags
	addressed bool
}

func a6LocalDevices(devices []a6Device) bool {
	activeLoopback := false
	for _, dev := range devices {
		if dev.name == "lo" && dev.flags&net.FlagLoopback != 0 {
			activeLoopback = dev.flags&net.FlagUp != 0
			continue
		}
		if dev.flags&net.FlagUp != 0 || dev.addressed {
			return false
		}
	}
	return activeLoopback
}

func a6LocalRoutes(table string, ipv6 bool) bool {
	for line := range strings.SplitSeq(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		device := fields[0]
		if ipv6 {
			if len(fields) < 10 {
				return false
			}
			device = fields[len(fields)-1]
		} else if device == "Iface" {
			continue
		} else if len(fields) < 11 {
			return false
		}
		if device != "lo" {
			return false
		}
	}
	return true
}

func TestA6NamespaceNetworkGate(t *testing.T) {
	lo := a6Device{name: "lo", flags: net.FlagUp | net.FlagLoopback, addressed: true}
	dormant := a6Device{name: "sit0"}
	if !a6LocalDevices([]a6Device{lo, dormant}) {
		t.Fatal("dormant unnumbered tunnel rejected")
	}
	for _, other := range []a6Device{{name: "tunl0", flags: net.FlagUp}, {name: "eth0", addressed: true}, {name: "eth0", flags: net.FlagUp, addressed: true}} {
		if a6LocalDevices([]a6Device{lo, other}) {
			t.Fatal("enabled or addressed external interface accepted")
		}
	}
	if a6LocalDevices([]a6Device{dormant}) || a6LocalDevices([]a6Device{{name: "lo", flags: net.FlagLoopback}}) {
		t.Fatal("private loopback missing or down")
	}
	v4 := "Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\n"
	if !a6LocalRoutes(v4, false) || !a6LocalRoutes("", true) {
		t.Fatal("empty IPv4 route table rejected")
	}
	row4 := " 00000000 00000000 0001 0 0 0 00000000 0 0 0\n"
	row6 := strings.Repeat("0", 32) + " 00 " + strings.Repeat("0", 32) + " 00 " + strings.Repeat("0", 32) + " ffffffff 00000001 00000000 00200200 "
	if !a6LocalRoutes(v4+"lo"+row4, false) || a6LocalRoutes(v4+"eth0"+row4, false) || !a6LocalRoutes(row6+"lo\n", true) || a6LocalRoutes(row6+"sit0\n", true) {
		t.Fatal("route check did not distinguish loopback and external destinations")
	}
}
