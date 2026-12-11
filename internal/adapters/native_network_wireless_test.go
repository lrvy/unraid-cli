package adapters

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNativeNetworkWireless(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := NativeNetwork{root: root}
	put := func(p, data string) { putServiceFixture(t, n, p, data) }
	put("/sys/class/net/wlan0/address", "02:aa:bb:cc:dd:10")
	put("/sys/class/net/wlan0/flags", "0x0")
	put("/sys/class/net/wlan0/phy80211/index", "0")
	put("/sys/class/ieee80211/phy0/index", "0")
	put("/sys/class/net/eth0/device/fixture", "1")
	put("/proc/sys/kernel/random/boot_id", "fixture-boot")
	put("/usr/local/emhttp/webGui/include/regions.key", "US|United States\nGB|United Kingdom\n")
	put("/usr/share/zoneinfo/iso3166.tab", "CA\tCanada\n")
	profile := "[Fixture Wifi]\nGROUP=\"active\"\nSECURITY=\"open\"\nDHCP4=\"yes\"\n"
	before := "[wlan0]\nWIFI=\"no\"\nREGION=\"GB\"\nREGION_XX=\"\"\n" + profile
	put(wirelessConfig, before)
	selectedSSID := "Fixture Wifi"
	dev := "wlan0"
	ssid := ""
	reg := "GB"
	calls := 0
	n.run = func(_ context.Context, tool string, args ...string) (string, error) {
		switch tool {
		case "/sbin/ip":
			if !slices.Equal(args, []string{"-j", "route", "get", "192.0.2.10"}) {
				t.Fatal("unexpected client route")
			}
			return "[{\"dev\":\"" + dev + "\"}]", nil
		case wirelessIW:
			if slices.Equal(args, []string{"reg", "get"}) {
				return "global\ncountry " + reg + ": DFS-TEST\n", nil
			}
			if !slices.Equal(args, []string{"dev", "wlan0", "link"}) {
				t.Fatal("unexpected iw argv", args)
			}
			if ssid == "" {
				return "Not connected.", nil
			}
			return "Connected to 02:aa:bb:cc:dd:ff (on wlan0)\n\tSSID: " + ssid + "\n", nil
		case wirelessScript:
			if len(args) != 1 {
				t.Fatal("unexpected wireless argv")
			}
			calls++
			if args[0] == "yes" {
				ssid = selectedSSID
				reg = "US"
				put("/sys/class/net/wlan0/flags", "0x1003")
				put("/var/local/emhttp/wireless.ini", "PORT=\"wlan0\"\nSSID=\""+selectedSSID+"\"\n")
			} else {
				ssid = ""
				if err := os.Remove(n.path("/var/local/emhttp/wireless.ini")); err != nil {
					t.Fatal(err)
				}
			}
			return "", nil
		default:
			t.Fatal("unexpected executable", tool)
			return "", errTarget
		}
	}
	peer := WithNetworkPeer(t.Context(), "192.0.2.10:4455")
	ctx := WithGrant(peer, wirelessAction, []string{"interface:wlan0"})
	if _, err := n.WirelessVersion(ctx, "interface:wlan0"); err == nil {
		t.Fatal("allowed modification of active path")
	}
	dev = "eth0"
	if _, err := n.UpdateWireless(peer, "wlan0", true, "US", ""); err == nil {
		t.Fatal("missing grant")
	}
	beforeVersion, err := n.WirelessVersion(ctx, "interface:wlan0")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"ZZZZ", "ZZ", "shell;", "us"} {
		if _, err = n.UpdateWireless(ctx, "wlan0", true, s, ""); !errors.Is(err, ErrNotApplied) || calls != 0 {
			t.Fatal("invalid region accepted", err)
		}
	}
	put(wirelessConfig, strings.Replace(before, `SECURITY="open"`, `SECURITY="PSK"`, 1))
	if _, err := n.UpdateWireless(ctx, "wlan0", true, "US", ""); !errors.Is(err, ErrNotApplied) || calls != 0 {
		t.Fatal("protected profile exposed to native pipeline", err)
	}
	put(wirelessConfig, before)
	write, err := n.UpdateWireless(ctx, "wlan0", true, "US", "")
	if err != nil || calls != 1 || !strings.Contains(write.Ref, ":enabled=yes:region=US:associated=true") {
		t.Fatal(write, err, calls)
	}
	raw, _ := n.radioFile()
	if !strings.Contains(string(raw), profile) {
		t.Fatal("saved profiles changed")
	}
	script, err := os.ReadFile(n.path(wirelessRecovery))
	if err != nil || !strings.Contains(string(script), "mode='no'") || strings.Contains(string(script), "Fixture Wifi") {
		t.Fatal("incomplete local recovery")
	}
	syntax := exec.Command("/bin/sh", "-n")
	syntax.Stdin = strings.NewReader(string(script))
	if err := syntax.Run(); err != nil {
		t.Fatal("invalid console recovery syntax", err)
	}
	if version, err := n.WirelessVersion(ctx, "interface:wlan0"); err != nil || version == beforeVersion {
		t.Fatal("generation did not change", err)
	}
	if _, err = n.UpdateWireless(ctx, "wlan0", true, "US", ""); err != nil || calls != 1 {
		t.Fatal("repeated unchanged apply", err)
	}
	profile2 := "[第二个网络]\nGROUP=\"saved\"\nSECURITY=\"open\"\n"
	put(wirelessConfig, string(raw)+profile2)
	selectedSSID = "第二个网络"
	if _, err := n.UpdateWireless(ctx, "wlan0", true, "US", selectedSSID); err != nil || calls != 2 {
		t.Fatal("open profile selection failed", err)
	}
	reread, _ := n.radioFile()
	if got := parseINI(string(reread)); got["Fixture Wifi"]["GROUP"] != "saved" || got[selectedSSID]["GROUP"] != "active" {
		t.Fatal("missed selected profile")
	}
	restore, err := os.ReadFile(n.path(wirelessRecovery))
	if err != nil || !strings.Contains(string(restore), "old='Fixture Wifi'") || !strings.Contains(string(restore), "chosen='第二个网络'") {
		t.Fatal("missing previous selection")
	}
	put("/proc/123/comm", "wpa_supplicant")
	put("/proc/123/cmdline", "wpa_supplicant\x00-i\x00eth0\x00")
	if _, err = n.UpdateWireless(ctx, "wlan0", false, "keep", ""); !errors.Is(err, ErrNotApplied) || calls != 2 {
		t.Fatal("stopped unrelated supplicant", err)
	}
	put("/proc/123/comm", "not-a-supplicant")
	write, err = n.UpdateWireless(ctx, "wlan0", false, "keep", "")
	if err != nil || calls != 3 || !strings.HasSuffix(write.Ref, ":associated=false") {
		t.Fatal(write, err)
	}
	ssid = "unverified"
	put("/var/local/emhttp/wireless.ini", "PORT=\"eth0\"\n")
	short, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err = n.UpdateWireless(short, "wlan0", false, "keep", ""); !errors.Is(err, ErrNotApplied) || calls != 3 {
		t.Fatal("accepted foreign active interface", err)
	}
}

func TestNativeNetworkWirelessConsoleRestore(t *testing.T) {
	// Exercise the actual recovery parser on synthetic files, replacing only
	// its absolute file locations and the native service invocation.
	root := t.TempDir()
	cfg := filepath.Join(root, "wireless.cfg")
	old := radioSettings{"yes", "GB", ""}
	data := "[wlan0]\nWIFI=\"yes\"\nREGION=\"US\"\nREGION_XX=\"\"\n[Fixture Wifi]\nGROUP=\"saved\"\nSECURITY=\"open\"\n[第二个网络]\nGROUP=\"active\"\nSECURITY=\"open\"\n"
	if err := os.WriteFile(cfg, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	script := strings.NewReplacer("/boot/config/wireless.cfg", cfg, "/boot/config/.wireless-recovery-", filepath.Join(root, ".wireless-recovery-"), wirelessScript, "/usr/bin/true").Replace(recoveryRadioScript(old, "Fixture Wifi", "第二个网络", false))
	cmd := exec.Command("/bin/sh", "-s")
	cmd.Stdin = strings.NewReader(script)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	dataOut, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m := parseINI(string(dataOut))
	if m["wlan0"]["WIFI"] != "yes" || m["wlan0"]["REGION"] != "GB" || m["Fixture Wifi"]["GROUP"] != "active" || m["第二个网络"]["GROUP"] != "saved" {
		t.Fatal("recovery did not restore the original country and profile selection")
	}
}

func TestNativeNetworkWirelessSavedPSK(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := NativeNetwork{root: root}
	put := func(path, s string) { putServiceFixture(t, n, path, s) }
	put("/sys/class/net/wlan0/address", "02:aa:bb:cc:dd:10")
	put("/sys/class/net/wlan0/flags", "0x1003")
	put("/sys/class/net/wlan0/phy80211/index", "0")
	put("/sys/class/ieee80211/phy0/index", "0")
	put("/proc/sys/kernel/random/boot_id", "synthetic-boot")
	put("/proc/901/comm", "wpa_supplicant")
	put("/proc/901/cmdline", "wpa_supplicant\x00-iwlan0\x00")
	const ssid = "测试图"
	const ap = "02:00:00:00:00:7a"
	// The adapter handles the saved native ciphertext as opaque bytes.
	const opaque = "AAAAAAAAAAAAAAAAAAAAAA=="
	profile := "[" + ssid + "]\nGROUP=\"active\"\nSECURITY=\"PSK\"\nPASSWORD=\"" + opaque + "\"\n"
	const radio = "[wlan0]\nWIFI=\"no\"\nREGION=\"GB\"\n"
	put(wirelessConfig, radio+profile)
	ctx := WithGrant(WithNetworkPeer(t.Context(), "127.0.0.1:442"), wirelessAction, []string{"interface:wlan0"})
	associated := false
	var status string
	checks := 0
	n.run = func(_ context.Context, name string, args ...string) (string, error) {
		switch {
		case name == wirelessIW && slices.Equal(args, []string{"reg", "get"}):
			return "global\ncountry GB: DFS-TEST\n", nil
		case name == wirelessIW && slices.Equal(args, []string{"dev", "wlan0", "link"}):
			if associated {
				return "Connected to " + ap + " (on wlan0)\n\tSSID: " + `\xe6\xb5\x8b\xe8\xaf\x95\xe5\x9b\xbe`, nil
			}
			return "Not connected.", nil
		case name == wirelessWPA && slices.Equal(args, []string{"-p", "/run/wpa_supplicant", "-i", "wlan0", "status"}):
			checks++
			return status, nil
		default:
			t.Fatal("unexpected wireless command or arguments")
			return "", errTarget
		}
	}
	checkUnapplied := func() {
		t.Helper()
		raw, err := n.radioFile()
		if err != nil {
			t.Fatal(err)
		}
		result, err := n.UpdateWireless(ctx, "wlan0", true, "keep", ssid)
		after, readErr := n.radioFile()
		if !errors.Is(err, ErrNotApplied) || result.Ref != "" || readErr != nil || string(raw) != string(after) {
			t.Fatal("protected startup changed the profile or returned success")
		}
		if _, err := os.Lstat(n.path(wirelessRecovery)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("rejected operation staged a recovery")
		}
	}
	checkUnapplied()
	// Even selecting an open profile could cause rc.wireless to try another
	// saved encrypted profile on startup. No helper or write is permitted.
	put(wirelessConfig, radio+"[Visitor]\nGROUP=\"active\"\nSECURITY=\"open\"\n"+strings.Replace(profile, "active", "saved", 1))
	if _, err := n.UpdateWireless(ctx, "wlan0", true, "keep", "Visitor"); !errors.Is(err, ErrNotApplied) {
		t.Fatal("protected fallback accepted")
	}
	if checks != 0 {
		t.Fatal("queried supplicant without association")
	}
	// The same read-only retry can succeed on a WPA2 profile that the local
	// operator already activated, after verifying the established handshake.
	associated = true
	put(wirelessConfig, strings.Replace(radio, "no", "yes", 1)+profile)
	put("/var/local/emhttp/wireless.ini", "PORT=\"wlan0\"\nSSID=\""+ssid+"\"\nSECURITY=\"PSK\"\nPASSWORD=\""+opaque+"\"\n")
	good := "ssid=\\xe6\\xb5\\x8b\\xe8\\xaf\\x95\\xe5\\x9b\\xbe\nbssid=" + ap + "\nkey_mgmt=WPA2-PSK\nwpa_state=COMPLETED\n"
	for _, status = range []string{
		strings.Replace(good, ap, "02:00:00:00:00:7b", 1),
		strings.Replace(good, "COMPLETED", "ASSOCIATING", 1),
		strings.Replace(good, "WPA2-PSK", "NONE", 1),
		strings.Replace(good, "ssid=\\xe6", "ssid=other\\xe6", 1),
	} {
		checkUnapplied()
	}
	status = good
	r, err := n.UpdateWireless(ctx, "wlan0", true, "keep", ssid)
	if err != nil || !strings.Contains(r.Ref, ":associated=true") || strings.Contains(r.Ref, opaque) || checks != 5 {
		t.Fatal("missing independently verified protected association")
	}
	for _, tc := range []struct {
		name, configured, negotiated, port string
		enterprise, ok                     bool
	}{
		{"WPA3 personal", "SAE", "SAE", "", false, true},
		{"WPA2-WPA3 negotiated SAE", "PSK SAE", "SAE", "", false, true},
		{"WPA2-WPA3 negotiated PSK", "PSK SAE", "WPA2-PSK", "", false, true},
		{"roaming personal", "FT/SAE", "FT-SAE", "", false, true},
		{"wrong personal suite", "SAE", "WPA2-PSK", "", false, false},
		{"enterprise", "IEEE 802.1X", "WPA2/IEEE 802.1X/EAP", "Authorized", true, true},
		{"enterprise sha256", "IEEE 802.1X/SHA-256", "WPA2-EAP-SHA256", "Authorized", true, true},
		{"enterprise unauthorized port", "IEEE 802.1X", "WPA2/IEEE 802.1X/EAP", "Unauthorized", true, false},
		{"auto enterprise missing identity", "auto", "WPA2/IEEE 802.1X/EAP", "Authorized", false, false},
		{"auto refuses open fallback", "auto", "NONE", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := "SECURITY=\"" + tc.configured + "\"\nPASSWORD=\"" + opaque + "\"\n"
			if tc.enterprise {
				block += "USERNAME=\"" + opaque + "\"\n"
			}
			config := strings.Replace(radio, "no", "yes", 1) + "[" + ssid + "]\nGROUP=\"active\"\n" + block
			put(wirelessConfig, config)
			live := "PORT=\"wlan0\"\nSSID=\"" + ssid + "\"\n" + block
			put("/var/local/emhttp/wireless.ini", live)
			status = strings.Replace(good, "WPA2-PSK", tc.negotiated, 1) + "suppPortStatus=" + tc.port + "\n"
			result, err := n.UpdateWireless(ctx, "wlan0", true, "keep", ssid)
			if tc.ok && (err != nil || !strings.Contains(result.Ref, ":associated=true")) ||
				!tc.ok && (!errors.Is(err, ErrNotApplied) || result.Ref != "") {
				t.Fatal("protected association result did not match saved and negotiated suites")
			}
			reread, err := n.radioFile()
			if err != nil || string(reread) != config {
				t.Fatal("observation changed saved profile")
			}
			// A status for this BSSID must not acknowledge different credentials
			// loaded in emhttp, even when the text of the SSID is unchanged.
			put("/var/local/emhttp/wireless.ini", strings.Replace(live, opaque, "AQEBAQEBAQEBAQEBAQEBAQ==", 1))
			if _, err := n.UpdateWireless(ctx, "wlan0", true, "keep", ssid); !errors.Is(err, ErrNotApplied) {
				t.Fatal("accepted an unrelated runtime profile")
			}
		})
	}
}

func TestNativeNetworkWirelessProtectedConsoleRestore(t *testing.T) {
	for _, known := range []bool{false, true} {
		dir := t.TempDir()
		cfg := filepath.Join(dir, "wireless.cfg")
		helper := filepath.Join(dir, "wireless")
		called := filepath.Join(dir, "helper-called")
		if err := os.WriteFile(helper, []byte("#!/bin/sh\ntouch \"$MARKER\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		// The operator might have added an encrypted profile since the
		// recovery file was created. Native INI accepts assignment whitespace.
		raw := "[wlan0]\nWIFI=\"no\"\nREGION=\"US\"\nREGION_XX=\"\"\n[Saved Wifi]\nGROUP=\"active\"\nSECURITY=\"PSK\"\n  PASSWORD = \"AAAAAAAAAAAAAAAAAAAAAA==\"\n"
		if err := os.WriteFile(cfg, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		script := strings.NewReplacer(wirelessConfig, cfg, "/boot/config/.wireless-recovery-", filepath.Join(dir, ".wireless-recovery-"), wirelessScript, helper).Replace(recoveryRadioScript(radioSettings{"yes", "GB", ""}, "", "", known))
		cmd := exec.Command("/bin/sh", "-s")
		cmd.Stdin = strings.NewReader(script)
		cmd.Env = append(os.Environ(), "MARKER="+called)
		output, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(output), "local console") || strings.Contains(string(output), "AAAAAAAA") {
			t.Fatal("protected recovery did not request private local reconnection")
		}
		if _, err := os.Stat(called); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("recovery dispatched an unsafe native join")
		}
		resaved, err := os.ReadFile(cfg)
		if err != nil || !strings.Contains(string(resaved), "WIFI=\"no\"\nREGION=\"GB\"") || !strings.Contains(string(resaved), "  PASSWORD = \"AAAAAAAAAAAAAAAAAAAAAA==\"") {
			t.Fatal("recovery lost prior settings or profile ciphertext")
		}
	}
}
