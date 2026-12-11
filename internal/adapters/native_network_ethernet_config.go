package adapters

import (
	"bytes"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const ethernetConfig = "/boot/config/network.cfg"

var ethernetKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]*(\[(0|[1-9][0-9]*)(,(0|[1-9][0-9]*))?\])?$`)
var ethernetName = regexp.MustCompile(`^(eth|br|bond)(0|[1-9][0-9]{0,3})$`)

// Only native network settings may be sourced. In particular, arbitrary shell
// environment variables must never be installed by a configuration rewrite.
var ethernetSetting = regexp.MustCompile(`^(SYSNICS|IFNAME|HWADDR|BONDING|BONDING_MIIMON|BONDING_MODE|BONDNAME|BONDNICS|BRFD|BRIDGING|BRNAME|BRNICS|BRSTP|DESCRIPTION|DHCP6?_KEEPRESOLV|DHCP_TIMEOUT|DHCP_NOIPV4LL|DNS6?_SERVER[1-4]|GATEWAY6?|IPADDR6?|METRIC6?|MTU|NETMASK6?|PRIVACY6|PROTOCOL|TYPE|USE_DHCP6?|USE_GW[46]|USE_MTU|VLANID|VLANS)$`)
var ethernetOperand = regexp.MustCompile(`^[A-Za-z0-9_ :/.,%+-]*$`)

func ethernetLiteral(key, value string) bool {
	base, _, _ := strings.Cut(key, "[")
	if !ethernetKey.MatchString(key) || !ethernetSetting.MatchString(base) || !utf8.ValidString(value) || strings.ContainsAny(value, "\"\x60$\\") || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return false
	}
	return base == "DESCRIPTION" || ethernetOperand.MatchString(value)
}

// Unraid removes DOS line endings before sourcing the file. Bash recognizes
// only ASCII space and tab as blank separators in these assignment lines.
func ethernetLine(raw string) (string, error) {
	if line, ok := strings.CutSuffix(raw, "\r\n"); ok {
		raw = line
	} else {
		raw = strings.TrimSuffix(raw, "\n")
	}
	if strings.ContainsAny(raw, "\r\x00") || !utf8.ValidString(raw) {
		return "", errTarget
	}
	return strings.Trim(raw, " \t"), nil
}
func ethernetFields(before []byte) (map[string]string, error) {
	out := map[string]string{}
	for raw := range strings.SplitAfterSeq(string(before), "\n") {
		line, e := ethernetLine(raw)
		if e != nil {
			return nil, e
		}
		if line == "" || line[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, errTarget
		}
		if _, dupe := out[k]; dupe {
			return nil, errTarget
		}
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		} else if strings.Contains(v, " ") || !ethernetOperand.MatchString(v) {
			return nil, errTarget
		}
		if !ethernetLiteral(k, v) {
			return nil, errTarget
		}
		out[k] = v
	}
	return out, nil
}
func ethernetPatch(before []byte, changes map[string]string, remove []string) ([]byte, error) {
	if _, err := ethernetFields(before); err != nil {
		return nil, err
	}
	for k, v := range changes {
		if !ethernetLiteral(k, v) {
			return nil, errTarget
		}
	}
	newline := "\n"
	if bytes.Contains(before, []byte("\r\n")) {
		newline = "\r\n"
	}
	pending := maps.Clone(changes)
	deleted := make(map[string]bool, len(remove))
	for _, k := range remove {
		if !ethernetKey.MatchString(k) {
			return nil, errTarget
		}
		deleted[k] = true
	}
	var out strings.Builder
	for _, line := range strings.SplitAfter(string(before), "\n") {
		trimmed, _ := ethernetLine(line)
		k, _, ok := strings.Cut(trimmed, "=")
		if v, replace := pending[k]; ok && replace {
			fmt.Fprintf(&out, "%s=\"%s\"%s", k, v, newline)
			delete(pending, k)
			continue
		}
		if !ok || !deleted[k] {
			out.WriteString(line)
		}
	}
	if len(pending) > 0 && out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
		out.WriteString(newline)
	}
	for _, k := range slices.Sorted(maps.Keys(pending)) {
		fmt.Fprintf(&out, "%s=\"%s\"%s", k, pending[k], newline)
	}
	return []byte(out.String()), nil
}
func (n NativeNetwork) ethernetIndex(config []byte, iface string) (int, error) {
	if !ethernetRuleName.MatchString(iface) || !ethernetName.MatchString(iface) {
		return -1, errTarget
	}
	f, e := ethernetFields(config)
	if e != nil {
		return -1, e
	}
	count, e := strconv.Atoi(f["SYSNICS"])
	if e != nil || count < 1 || count > 4096 {
		return -1, errTarget
	}
	suffix := strings.TrimPrefix(iface, "eth")
	result := -1
	for i := 0; i < count; i++ {
		logical := f[fmt.Sprintf("IFNAME[%d]", i)]
		if logical == "" {
			logical = fmt.Sprintf("eth%d", i)
		}
		if logical == iface || logical == "br"+suffix || logical == "bond"+suffix {
			if result >= 0 {
				return -1, errTarget
			}
			result = i
		}
	}
	if result < 0 {
		return -1, errTarget
	}
	return result, nil
}
