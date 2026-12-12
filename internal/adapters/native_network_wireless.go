package adapters

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const wirelessAction = "network.wireless.update"
const wirelessConfig = "/boot/config/wireless.cfg"
const wirelessScript = "/usr/local/emhttp/webGui/scripts/wireless"
const wirelessRecovery = "/boot/config/plugins/unraid-cli/recovery/restore-wireless.sh"
const wirelessIW = "/usr/sbin/iw"
const wirelessWPA = "/usr/sbin/wpa_cli"

var regCode = regexp.MustCompile(`^[A-Z]{2}$`)
var profileKey = regexp.MustCompile(`^(GROUP|SECURITY|USERNAME|PASSWORD|ATTR[1-4]|(DHCP|IP|MASK|GATEWAY|DNS|SERVER)[46])$`)
var radioText = regexp.MustCompile(`^[\p{L}\p{N} /_.:%+=,@()#-]*$`)
var wiredDevice = regexp.MustCompile(`^eth[0-9]+$`)
var wiredAggregate = regexp.MustCompile(`^(br|bond)[0-9]+$`)

type radioSettings struct{ Mode, Region, Manual string }
type radioState struct {
	liveSSID, bssid, liveProfile            string
	supplicant                              bool
	configured                              bool
	data                                    []byte
	settings                                radioSettings
	profiles                                []string
	selected                                string
	protected                               bool
	ssid, phy, region, peer, boot, identity string
	up                                      bool
}

func radioFields(data []byte) (radioSettings, []string, bool, error) {
	m := parseINI(string(data))
	section := m["wlan0"]
	if len(bytes.TrimSpace(data)) > 0 && section == nil {
		return radioSettings{}, nil, false, errTarget
	}
	mode := section["WIFI"]
	if mode == "" {
		mode = "no"
	}
	settings := radioSettings{mode, section["REGION"], section["REGION_XX"]}
	if (mode != "yes" && mode != "no") || (settings.Region != "" && settings.Region != "00" && !regCode.MatchString(settings.Region)) || (settings.Manual != "" && !regCode.MatchString(settings.Manual)) {
		return settings, nil, false, errTarget
	}
	var profiles []string
	protected := false
	for name, v := range m {
		if name == "" || name == "wlan0" {
			continue
		}
		if !radioText.MatchString(name) {
			return settings, nil, false, errTarget
		}
		for k, val := range v {
			if !profileKey.MatchString(k) || !radioText.MatchString(val) {
				return settings, nil, false, errTarget
			}
		}
		if v["GROUP"] != "active" && v["GROUP"] != "saved" {
			return settings, nil, false, errTarget
		}
		profiles = append(profiles, name)
		if v["PASSWORD"] != "" || v["USERNAME"] != "" || v["SECURITY"] != "open" {
			protected = true
		}
	}
	slices.Sort(profiles)
	return settings, profiles, protected, nil
}

func radioConfig(data []byte, s radioSettings, ssid string) ([]byte, error) {
	// The wireless helper uses the first section name as its interface.
	var lines []string
	if len(data) > 0 {
		lines = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	result := make([]string, 0, len(lines)+4)
	section := ""
	seen := false
	sections := map[string]bool{}
	for _, line := range lines {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "[") && strings.HasSuffix(l, "]") {
			section = strings.Trim(l, "[]\"")
			if sections[section] {
				return nil, errTarget
			}
			sections[section] = true
			if !seen && section != "wlan0" {
				return nil, errTarget
			}
			if section == "wlan0" {
				if seen {
					return nil, errTarget
				}
				seen = true
			}
			result = append(result, line)
			if section == "wlan0" {
				result = append(result, fmt.Sprintf("WIFI=\"%s\"", s.Mode), fmt.Sprintf("REGION=\"%s\"", s.Region), fmt.Sprintf("REGION_XX=\"%s\"", s.Manual))
			}
			continue
		}
		k, v, assignment := strings.Cut(l, "=")
		if ssid != "" && section != "" && section != "wlan0" && assignment && strings.TrimSpace(k) == "GROUP" {
			group := "saved"
			if section == ssid {
				group = "active"
			}
			if strings.Trim(strings.TrimSpace(v), "\"") == group {
				result = append(result, line)
			} else {
				result = append(result, "GROUP=\""+group+"\"")
			}
			continue
		}
		if section == "wlan0" && assignment && slices.Contains([]string{"WIFI", "REGION", "REGION_XX"}, strings.TrimSpace(k)) {
			continue
		}
		result = append(result, line)
	}
	if !seen {
		result = append(result, "[wlan0]", fmt.Sprintf("WIFI=\"%s\"", s.Mode), fmt.Sprintf("REGION=\"%s\"", s.Region), fmt.Sprintf("REGION_XX=\"%s\"", s.Manual))
	}
	return []byte(strings.Join(result, "\n") + "\n"), nil
}

func (n NativeNetwork) radioFile() ([]byte, error) {
	path := n.path(wirelessConfig)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return regular(path)
}

// A radio operation may change global regulatory state and the native script
// can stop every supplicant. Refuse multi-radio or unrelated supplicant setups.
func (n NativeNetwork) radioScope() (bool, error) {
	owned := false
	phys, err := os.ReadDir(n.path("/sys/class/ieee80211"))
	if err != nil || len(phys) != 1 {
		return false, errTarget
	}
	entries, err := os.ReadDir(n.path("/proc"))
	if err != nil {
		return false, err
	}
	for _, p := range entries {
		if _, err := strconv.ParseUint(p.Name(), 10, 32); err != nil {
			continue
		}
		dir := filepath.Join("/proc", p.Name())
		comm, err := file(n.path(filepath.Join(dir, "comm")))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if comm != "wpa_supplicant" {
			continue
		}
		args, err := os.ReadFile(n.path(filepath.Join(dir, "cmdline")))
		if err != nil {
			return false, errTarget
		}
		argv := strings.Split(string(args), "\x00")
		count := 0
		for i, a := range argv {
			switch {
			case a == "-N":
				return false, errTarget
			case a == "-i":
				if i+1 >= len(argv) || argv[i+1] != "wlan0" {
					return false, errTarget
				}
				count++
			case strings.HasPrefix(a, "-i") && len(a) > 2:
				if a != "-iwlan0" {
					return false, errTarget
				}
				count++
			}
		}
		if count != 1 || owned {
			return false, errTarget
		}
		owned = true
	}
	return owned, nil
}

func (n NativeNetwork) wiredPath(dev string, depth int) bool {
	if depth > 4 {
		return false
	}
	if dev == "lo" {
		return true
	}
	if wiredDevice.MatchString(dev) {
		_, err := os.Stat(n.path("/sys/class/net/" + dev + "/device"))
		_, wifi := os.Stat(n.path("/sys/class/net/" + dev + "/wireless"))
		return err == nil && errors.Is(wifi, os.ErrNotExist)
	}
	if !wiredAggregate.MatchString(dev) {
		return false
	}
	parts, err := os.ReadDir(n.path("/sys/class/net/" + dev))
	if err != nil {
		return false
	}
	found := false
	for _, entry := range parts {
		if lower, ok := strings.CutPrefix(entry.Name(), "lower_"); ok {
			found = true
			if !n.wiredPath(lower, depth+1) {
				return false
			}
		}
	}
	return found
}

func (n NativeNetwork) observeRadio(ctx context.Context) (radioState, error) {
	var r radioState
	var e error
	r.peer, e = n.peerDevice(ctx)
	if e != nil || !n.wiredPath(r.peer, 0) {
		return r, errTarget
	}
	if r.supplicant, e = n.radioScope(); e != nil {
		return r, e
	}
	r.data, e = n.radioFile()
	if e != nil {
		return r, e
	}
	r.settings, r.profiles, r.protected, e = radioFields(r.data)
	for name, row := range parseINI(string(r.data)) {
		if row["GROUP"] == "active" {
			if r.selected != "" {
				return r, errTarget
			}
			r.selected = name
		}
	}
	if e != nil {
		return r, e
	}
	r.boot, e = file(n.path("/proc/sys/kernel/random/boot_id"))
	if e != nil || r.boot == "" {
		return r, errTarget
	}
	r.identity, e = file(n.path("/sys/class/net/wlan0/address"))
	if e != nil || r.identity == "" {
		return r, errTarget
	}
	flags, e := file(n.path("/sys/class/net/wlan0/flags"))
	if e != nil {
		return r, e
	}
	num, e := strconv.ParseUint(flags, 0, 32)
	if e != nil {
		return r, errTarget
	}
	r.up = num&1 != 0
	r.phy, e = file(n.path("/sys/class/net/wlan0/phy80211/index"))
	if e != nil {
		return r, e
	}
	if _, e = strconv.ParseUint(r.phy, 10, 32); e != nil {
		return r, errTarget
	}
	link, e := n.run.run(ctx, wirelessIW, "dev", "wlan0", "link")
	if e != nil {
		return r, e
	}
	if strings.TrimSpace(link) != "Not connected." {
		first, _, _ := strings.Cut(link, "\n")
		fields := strings.Fields(first)
		if len(fields) != 5 || fields[0] != "Connected" || fields[1] != "to" || fields[3] != "(on" || fields[4] != "wlan0)" {
			return r, errTarget
		}
		ap, err := net.ParseMAC(fields[2])
		if err != nil || len(ap) != 6 {
			return r, errTarget
		}
		r.bssid = ap.String()
		for line := range strings.SplitSeq(link, "\n") {
			if s, ok := strings.CutPrefix(strings.TrimSpace(line), "SSID: "); ok {
				r.ssid, e = strconv.Unquote("\"" + s + "\"")
				if e != nil {
					return r, errTarget
				}
			}
		}
		if r.ssid == "" {
			return r, errTarget
		}
	}
	reg, e := n.run.run(ctx, wirelessIW, "reg", "get")
	if e != nil {
		return r, e
	}
	target := ""
	global := ""
	own := ""
	for line := range strings.SplitSeq(reg, "\n") {
		line = strings.TrimSpace(line)
		if line == "global" || strings.HasPrefix(line, "phy#") {
			target = strings.Fields(line)[0]
			continue
		}
		if code, ok := strings.CutPrefix(line, "country "); ok {
			c, _, ok := strings.Cut(code, ":")
			if !ok || c != "00" && !regCode.MatchString(c) {
				return r, errTarget
			}
			switch target {
			case "global":
				global = c
			case "phy#" + r.phy:
				own = c
			}
		}
	}
	r.region = global
	if own != "" {
		r.region = own
	}
	if r.region == "" {
		return r, errTarget
	}
	live, e := os.ReadFile(n.path("/var/local/emhttp/wireless.ini"))
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return r, e
	}
	if e == nil {
		ini := parseINI(string(live))[""]
		if ini["PORT"] != "wlan0" {
			return r, errTarget
		}
		for line := range strings.SplitSeq(strings.TrimSpace(string(live)), "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok || k != "PORT" && k != "SSID" && !profileKey.MatchString(k) || len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' || !radioText.MatchString(v[1:len(v)-1]) {
				return r, errTarget
			}
		}
		r.configured = true
		r.liveSSID = ini["SSID"]
		r.liveProfile = radioAuthVersion(ini)
	}
	return r, nil
}

func (n NativeNetwork) WirelessVersion(ctx context.Context, key string) (string, error) {
	if key != "interface:wlan0" {
		return "", errTarget
	}
	r, e := n.observeRadio(ctx)
	if e != nil {
		return "", e
	}
	return hash(strings.Join([]string{hash(string(r.data)), r.boot, r.identity, r.phy, r.peer, r.region, r.ssid, r.bssid, r.liveSSID, r.liveProfile, strconv.FormatBool(r.configured), strconv.FormatBool(r.supplicant), strconv.FormatBool(r.up)}, "\x00")), nil
}

func (n NativeNetwork) chooseRegion(s radioSettings, region string) (radioSettings, error) {
	switch region {
	case "", "keep":
		return s, nil
	case "auto":
		s.Region = ""
		s.Manual = ""
		return s, nil
	}
	if !regCode.MatchString(region) {
		return s, errTarget
	}
	list, e := file(n.path("/usr/local/emhttp/webGui/include/regions.key"))
	if e != nil {
		return s, e
	}
	for line := range strings.SplitSeq(list, "\n") {
		k, _, _ := strings.Cut(line, "|")
		if k == region {
			s.Region = region
			s.Manual = ""
			return s, nil
		}
	}
	iso, err := file(n.path("/usr/share/zoneinfo/iso3166.tab"))
	if err != nil {
		return s, err
	}
	for line := range strings.SplitSeq(iso, "\n") {
		k, _, ok := strings.Cut(line, "\t")
		if ok && k == region {
			s.Region = "00"
			s.Manual = region
			return s, nil
		}
	}
	return s, errTarget
}

func recoveryRadioScript(s radioSettings, oldSSID, newSSID string, protected bool) string {
	// Only validated non-secret fields are embedded. Preserve all profiles
	// and unrelated settings if a later administrator invokes recovery.
	return fmt.Sprintf(`#!/bin/sh
set -eu
umask 077
cfg=/boot/config/wireless.cfg
tmp=$(mktemp /boot/config/.wireless-recovery-XXXXXX)
trap 'rm -f "$tmp"' EXIT
mode='%s'
manual_reconnect=no
if [ "$mode" = yes ] && { [ '%t' = true ] || ! awk '
/^[[:space:]]*(USERNAME|PASSWORD)[[:space:]]*=/ {
  v=substr($0,index($0,"=")+1); gsub(/^[[:space:]]+|[[:space:]]+$/, "", v)
  if (v!="" && v!="\"\"") exit 1
}' "$cfg"; }; then
  mode=no
  manual_reconnect=yes
fi
awk -v mode="$mode" -v reg='%s' -v manual='%s' -v old='%s' -v chosen='%s' '
/^\["?wlan0"?\]/ { print; print "WIFI=\"" mode "\""; print "REGION=\"" reg "\""; print "REGION_XX=\"" manual "\""; main=1; next }
/^\[/ {main=0; name=$0; sub(/^\["?/, "", name); sub(/"?\][[:space:]]*$/, "", name)}
!main && chosen!="" && /^(GROUP)[[:space:]]*=/ && (name==chosen || name==old) {print "GROUP=\"" (name==old ? "active" : "saved") "\""; next}
main && /^(WIFI|REGION|REGION_XX)[[:space:]]*=/ {next}
{print}
' "$cfg" > "$tmp"
mv "$tmp" "$cfg"
if [ "$manual_reconnect" = yes ]; then
  echo 'Restored the selection and region with wireless startup disabled. Use the local console to reconnect the protected profile.' >&2
  exit 1
fi
exec /usr/local/emhttp/webGui/scripts/wireless '%s'
`, s.Mode, protected, s.Region, s.Manual, oldSSID, newSSID, s.Mode)
}

// SECURITY can be selected explicitly or inherited from the scanned ATTR3.
func radioSecurity(profile map[string]string) string {
	s := profile["SECURITY"]
	if s == "" {
		s = profile["ATTR3"]
	}
	return strings.ReplaceAll(s, "IEEE 802", "IEEE-802")
}

func radioAuthVersion(profile map[string]string) string {
	return hash(strings.Join([]string{radioSecurity(profile), profile["USERNAME"], profile["PASSWORD"]}, "\x00"))
}

func radioSuiteMatches(profile, status map[string]string) bool {
	var mode string
	enterprise := false
	switch status["key_mgmt"] {
	case "WPA2-PSK":
		mode = "PSK"
	case "FT-PSK":
		mode = "FT/PSK"
	case "SAE":
		mode = "SAE"
	case "FT-SAE":
		mode = "FT/SAE"
	case "WPA2/IEEE 802.1X/EAP":
		mode, enterprise = "IEEE-802.1X", true
	case "WPA2-EAP-SHA256":
		mode, enterprise = "IEEE-802.1X/SHA-256", true
	case "FT-EAP":
		mode, enterprise = "FT/IEEE-802.1X", true
	default:
		return false
	}
	suites := radioSecurity(profile)
	if suites != "auto" && !slices.Contains(strings.Fields(suites), mode) {
		return false
	}
	if profile["PASSWORD"] == "" || enterprise != (profile["USERNAME"] != "") {
		return false
	}
	return !enterprise || status["suppPortStatus"] == "Authorized"
}

func (n NativeNetwork) matchesRadio(ctx context.Context, r radioState, want radioSettings, ssid string) bool {
	if r.settings != want {
		return false
	}
	if want.Mode == "no" {
		return r.ssid == "" && !r.configured && !r.supplicant
	}
	region := want.Region
	if region == "00" {
		region = want.Manual
	}
	if !r.up || region != "" && r.region != region {
		return false
	}
	if len(r.profiles) == 0 {
		return r.ssid == ""
	}
	if r.ssid != r.liveSSID || !slices.Contains(r.profiles, r.ssid) || ssid != "" && (ssid != r.ssid || ssid != r.selected) {
		return false
	}
	if !r.protected {
		return true
	}
	profile := parseINI(string(r.data))[r.ssid]
	if profile["SECURITY"] == "open" && profile["PASSWORD"] == "" && profile["USERNAME"] == "" {
		return true
	}
	// A matching SSID does not prove that the supplicant authenticated to
	// that AP. STATUS reports the negotiated suite and BSSID without a PSK.
	if !r.supplicant || r.liveProfile != radioAuthVersion(profile) {
		return false
	}
	raw, err := n.run.run(ctx, wirelessWPA, "-p", "/run/wpa_supplicant", "-i", "wlan0", "status")
	if err != nil {
		return false
	}
	status := parseINI(raw)[""]
	if status["wpa_state"] != "COMPLETED" || !radioSuiteMatches(profile, status) || !strings.EqualFold(status["bssid"], r.bssid) {
		return false
	}
	// wpa_supplicant can represent non-ASCII SSID bytes as hex escapes.
	actual, err := strconv.Unquote("\"" + status["ssid"] + "\"")
	return err == nil && actual == r.ssid
}

func (n NativeNetwork) UpdateWireless(ctx context.Context, id string, enabled bool, region, ssid string) (Reference, error) {
	if id != "wlan0" {
		return Reference{}, ErrNotApplied
	}
	if e := authorize(ctx, wirelessAction, "interface:wlan0"); e != nil {
		return Reference{}, e
	}
	before, e := n.observeRadio(ctx)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	want, e := n.chooseRegion(before.settings, region)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	want.Mode = "no"
	if enabled {
		want.Mode = "yes"
	}
	if ssid != "" && (!enabled || len(ssid) > 32 || !slices.Contains(before.profiles, ssid)) {
		return Reference{}, ErrNotApplied
	}
	if n.matchesRadio(ctx, before, want, ssid) {
		return before.radioReceipt(), nil
	}
	// Unraid 7.4.1 rc.M starts rc.wireless on every boot. Its active
	// and fallback PSK profiles pass the decrypted password to a subprocess.
	// SAE and EAP recreate a plaintext config with the caller's umask.
	// An agent-only supplicant configuration cannot protect a later boot.
	if enabled && before.protected {
		return Reference{}, ErrNotApplied
	}
	next, e := radioConfig(before.data, want, ssid)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	old, chosen := "", ""
	if ssid != "" && before.selected != ssid {
		old, chosen = before.selected, ssid
	}
	if e = disk.Write(n.path(wirelessRecovery), []byte(recoveryRadioScript(before.settings, old, chosen, before.protected))); e != nil {
		return Reference{}, ErrNotApplied
	}
	if data, e := n.radioFile(); e != nil || !bytes.Equal(data, before.data) {
		return Reference{}, ErrNotApplied
	}
	if e = disk.Write(n.path(wirelessConfig), next); e != nil {
		return Reference{}, e
	}
	if _, e = n.run.run(ctx, wirelessScript, want.Mode); e != nil {
		return Reference{}, e
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		current, e := n.observeRadio(ctx)
		if e == nil && current.peer == before.peer && bytes.Equal(current.data, next) && n.matchesRadio(ctx, current, want, ssid) {
			return current.radioReceipt(), nil
		}
		select {
		case <-ctx.Done():
			return Reference{}, ctx.Err()
		case <-tick.C:
		}
	}
}

func (r radioState) radioReceipt() Reference {
	return Reference{Ref: "wifi:" + hash(string(r.data)) + ":enabled=" + r.settings.Mode + ":region=" + r.region + ":associated=" + strconv.FormatBool(r.ssid != "")}
}
