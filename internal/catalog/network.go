package catalog

import (
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

func addNetworkWrites(write func(string, string, map[string]Schema, []string, string)) {
	addNetworkInterfaceWrites(write)
	toggle := pattern(`^(yes|no)$`)
	write("network.tls_certificate.provision", "host", nil, nil, "Official certificate provisioning or renewal for the licensed, connected server. The receipt records the public leaf fingerprint, expiry, served SNI certificate and default redirect setting.")
	write("network.tls_certificate.update", "host", map[string]Schema{"credential_ref": uuid}, []string{"credential_ref"}, "Locally served and saved replacement certificate for the management hostname. Supply PEM chain and matching private key through the one-use credential channel.")
	write("network.tailscale.install", "host", nil, nil, "Approved stable plugin digests, package registration, daemon version and local login state")
	write("network.ssh.update", "host", map[string]Schema{"enabled": Bool, "port": {Type: "integer", Minimum: 1, Maximum: 65535}}, []string{"enabled", "port"}, "Saved ident.cfg, emhttp state, sshd listeners and local SSH banner. Console recovery is available at /boot/config/plugins/unraid-cli/recovery/restore-ssh.sh.")
	write("network.outgoing_proxy.update", "host", map[string]Schema{
		"slot": {Type: "integer", Maximum: 3}, "active": pattern(`^[0-3]$`), "name": pattern(`^([A-Za-z0-9][A-Za-z0-9 _.()-]{0,34})?$`), "url": pattern(`^(http://([A-Za-z0-9.-]+|\[[0-9A-Fa-f:]+\]):[0-9]{1,5})?$`), "credential_ref": uuid, "clear_credentials": pattern(`^yes$`),
	}, []string{"slot"}, "Saved selected proxy slot, generated system configuration and proxy connection check. Authenticated slots may be staged while inactive.")
	port := pattern(`^[1-9][0-9]{0,4}$`)
	write("network.management_access.update", "host", map[string]Schema{"public_origin": pattern(`^https?://[^/?#@ ]+/?$`), "USE_SSL": pattern(`^(yes|no|auto)$`), "USE_TELNET": toggle, "USE_SSH": toggle, "PORT": port, "PORTSSL": port, "PORTSSH": port, "PORTTELNET": port}, []string{"public_origin"}, "Local listeners and saved configuration are checked. The original run remains pending until the client confirms at the new WebUI URL or the watchdog restores prior settings.")
	write("network.management_access.confirm", "host", map[string]Schema{"stage_id": pattern(`^[0-9a-f]{64}$`), "credential_ref": uuid}, []string{"stage_id", "credential_ref"}, "Single-use proof from the authenticated WebUI at the proposed origin, bound to the original owner and run.")
	listenPort := Schema{Type: "integer", Minimum: 1, Maximum: 65535}
	address := pattern(`^[a-fA-F0-9:.]+/[0-9]{1,3}$`)
	key := pattern(`^[A-Za-z0-9+/]{43}=$`)
	write("network.wireguard.tunnel.import", "tunnel", map[string]Schema{"credential_ref": uuid}, []string{"credential_ref"}, "Import a declarative server tunnel into an unused name using a one-use configuration file. Saved address, listen port, public identity and single-host peer grants are read back while the tunnel is inactive.")
	write("network.wireguard.tunnel.create", "tunnel", map[string]Schema{"address": address, "listen_port": listenPort, "credential_ref": uuid}, []string{"address", "listen_port"}, "Persisted WireGuard server config and public identity of the selected tunnel")
	write("network.wireguard.tunnel.update", "tunnel", map[string]Schema{"listen_port": listenPort}, []string{"listen_port"}, "Verified tunnel listen port in saved configuration and, when active, the kernel")
	write("network.wireguard.tunnel.delete", "tunnel", map[string]Schema{"confirm": Bool}, []string{"confirm"}, "Absence of the inactive tunnel and its local configuration. An empty tunnel or a canonical server import without external resources can be removed.")
	for _, op := range []string{"add", "delete"} {
		write("network.wireguard.peer."+op, "tunnel", map[string]Schema{"public_key": key, "allowed_ip": address}, []string{"public_key", "allowed_ip"}, "Exact public-key peer and single-host AllowedIP in the tunnel configuration and, when active, the kernel")
	}
	write("network.wireless.update", "interface", map[string]Schema{"enabled": Bool, "region": pattern(`^(auto|keep|[A-Z]{2})$`), "ssid": pattern(`^[^\p{Cc}]{1,32}$`)}, []string{"enabled"}, "Physical wlan0 state, regulatory setting and association for saved open networks. An unchanged WPA2-PSK association requires matching kernel and supplicant evidence. Console recovery preserves protected profiles.")
	for _, op := range []string{"join", "leave"} {
		write("network.smb.ad."+op, "host", map[string]Schema{"realm": pattern(`^[A-Za-z0-9.-]{3,80}$`), "account": pattern(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,39}$`), "credential_ref": uuid}, []string{"realm", "account", "credential_ref"}, "Configured Samba realm, local machine trust, exact computer account on the same domain controller and persisted trust database. The refreshed WebUI status is recorded separately.")
	}
	rule := Object(map[string]Schema{"interface": pattern(`^eth[0-9]+$`), "mac": pattern(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)}, "interface", "mac")
	write("network.interface_rules.update", "host", map[string]Schema{"rules": {Type: "array", Items: &rule, MinItems: 2, MaxItems: 128}}, []string{"rules"}, "Verified saved NIC-name mappings. At the local console, unraid-agent interface-rules-restore stages the previous rules. After reboot compare live assignments using network.interface_rules.get.")
	for _, op := range []string{"add", "delete"} {
		write("network.routing_rule."+op, "route", map[string]Schema{
			"gateway":   pattern(`^[a-f0-9:.]+$`),
			"interface": pattern(`^[A-Za-z0-9][A-Za-z0-9.-]{0,14}$`),
			"metric":    {Type: "integer", Minimum: 1, Maximum: 9999},
		}, []string{"metric"}, "Exact prefix, next hop and metric in the running kernel. Changing a default route requires a separately reachable client path and leaves a local recovery record.")
	}
	write("network.smb.service.update", "host", map[string]Schema{
		"shareSMBEnabled": pattern(`^(yes|no|ads)$`), "hideDotFiles": toggle, "enableFruit": toggle,
		"serverMultiChannel": toggle, "USE_NETBIOS": toggle, "USE_WSD": toggle,
	}, nil, "Saved SMB fields, emhttp state, and smbd listener")
	write("network.nfs.service.update", "host", map[string]Schema{
		"shareNFSEnabled": toggle, "fuse_remember": pattern(`^(-1|0|[1-9][0-9]{0,9})$`),
		"nfs_version": pattern(`^[34]$`), "nfs_threads": pattern(`^(8|16|32|64|128)$`),
	}, nil, "Saved NFS settings, kernel NFS state and active exports digest")
	write("network.ftp.service.update", "host", map[string]Schema{
		"enabled": toggle, "users": pattern(`^([a-z_][a-z0-9_-]{0,31}( [a-z_][a-z0-9_-]{0,31})*)?$`),
	}, []string{"enabled"}, "Persistent FTP user allowlist and current-boot inetd configuration and TCP listener")
}
func validNetworkPrefix(s string) bool {
	p, err := netip.ParsePrefix(s)
	return err == nil && !p.Addr().Is4In6() && p.Masked().String() == s
}
func (a Action) networkTargets(m M) ([]string, error) {
	bad := errors.New("invalid network input")
	if a.ID == "network.wireless.update" {
		if m["target"] != "wlan0" {
			return nil, bad
		}
		if ssid, ok := m["ssid"].(string); ok && (len(ssid) > 32 || m["enabled"] != true) {
			return nil, bad
		}
		return []string{"interface:wlan0"}, nil
	}
	if a.Target == "interface" || a.ID == "network.network_extra.update" {
		return a.networkInterfaceTargets(m)
	}
	if a.Target == "tunnel" {
		if a.ID == "network.wireguard.tunnel.delete" && m["confirm"] != true {
			return nil, bad
		}
		for _, k := range []string{"address", "allowed_ip"} {
			if v, ok := m[k].(string); ok {
				p, e := netip.ParsePrefix(v)
				if e != nil || p.String() != v || p.Addr().Is4In6() || p.Addr().IsLoopback() || p.Addr().IsMulticast() || p.Addr().IsUnspecified() || k == "allowed_ip" && p.Bits() != p.Addr().BitLen() {
					return nil, bad
				}
			}
		}
		return []string{"tunnel:" + m["target"].(string)}, nil
	}
	if a.ID == "network.management_access.update" {
		count := len(m)
		if m["target"] != nil {
			count--
		}
		if count < 2 {
			return nil, bad
		}
		for _, k := range []string{"PORT", "PORTSSL", "PORTSSH", "PORTTELNET"} {
			if v, ok := m[k].(string); ok {
				p, e := strconv.Atoi(v)
				if e != nil || p > 65535 {
					return nil, bad
				}
			}
		}
	}
	if a.ID == "network.outgoing_proxy.update" {
		slot := int(m["slot"].(float64))
		if slot < 0 || slot > 3 {
			return nil, bad
		}
		count := len(m)
		if m["target"] != nil {
			count--
		}
		if count < 2 || slot == 0 && (count != 2 || m["active"] == nil) || m["credential_ref"] != nil && m["clear_credentials"] != nil {
			return nil, bad
		}
	}
	if a.ID == "network.interface_rules.update" {
		names := map[string]bool{}
		macs := map[string]bool{}
		for _, entry := range m["rules"].([]any) {
			row := entry.(M)
			name, mac := row["interface"].(string), row["mac"].(string)
			if names[name] || macs[mac] {
				return nil, bad
			}
			names[name] = true
			macs[mac] = true
		}
	}
	if a.Target == "route" {
		t := m["target"].(string)
		gw, g := m["gateway"].(string)
		iface, i := m["interface"].(string)
		if !validNetworkPrefix(t) {
			return nil, bad
		}
		prefix, _ := netip.ParsePrefix(t)
		if prefix.Bits() == 0 && (!g || strings.ContainsAny(iface, "-_")) || prefix.Bits() != 0 && g == i {
			return nil, bad
		}
		if g {
			ip, err := netip.ParseAddr(gw)
			if err != nil || ip.String() != gw || ip.IsUnspecified() || ip.IsMulticast() || ip.Is4In6() || ip.Is4() != prefix.Addr().Is4() {
				return nil, bad
			}
			if prefix.Bits() == 0 && (ip.IsLoopback() || ip.Is6() && ip.IsLinkLocalUnicast() && !i || gw == "255.255.255.255") {
				return nil, bad
			}
		}
		return []string{"route:" + t}, nil
	}
	if strings.HasSuffix(a.ID, ".service.update") {
		if len(m) == 0 || len(m) == 1 && m["target"] != nil {
			return nil, bad
		}
		if val, ok := m["fuse_remember"].(string); ok {
			if _, err := strconv.ParseInt(val, 10, 32); err != nil {
				return nil, bad
			}
		}
		if list, ok := m["users"].(string); ok {
			if len(list) > 80 {
				return nil, bad
			}
			var names []string
			for _, name := range strings.Fields(list) {
				if name == "root" || slices.Contains(names, name) {
					return nil, bad
				}
				names = append(names, name)
			}
		}
	}
	return []string{"host"}, nil
}
