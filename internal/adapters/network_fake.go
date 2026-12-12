package adapters

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func (f FakeNetwork) RouteVersion(ctx context.Context, key string) (string, error) {
	defer f.locked("routeVersion")()
	target, ok := strings.CutPrefix(key, "route:")
	if !ok {
		return "", errTarget
	}
	if _, err := routePrefix(target); err != nil {
		return "", err
	}
	rows, err := json.Marshal(f.RouteTable)
	if err != nil {
		return "", err
	}
	return hash(f.Versions["host"] + key + string(rows)), nil
}
func (f FakeNetwork) ChangeRoute(ctx context.Context, target, gateway, iface string, metric int, add bool) (Reference, error) {
	action := "network.routing_rule.delete"
	if add {
		action = "network.routing_rule.add"
	}
	if err := authorize(ctx, action, "route:"+target); err != nil {
		return Reference{}, err
	}
	defer f.locked("changeRoute")()
	if f.Fail["route:"+target] {
		return Reference{}, ErrNotApplied
	}
	var kept []json.RawMessage
	matches := 0
	for _, b := range f.RouteTable {
		var r nativeRoute
		if err := json.Unmarshal(b, &r); err != nil {
			return Reference{}, err
		}
		if r.Dst == target && r.Metric == metric {
			if add || r.Gateway != gateway || iface != "" && r.Dev != iface {
				return Reference{}, ErrNotApplied
			}
			matches++
			continue
		}
		kept = append(kept, b)
	}
	if !add && matches != 1 {
		return Reference{}, ErrNotApplied
	}
	if add {
		if iface == "" {
			iface = "eth0"
		}
		b, err := json.Marshal(nativeRoute{Dst: target, Gateway: gateway, Dev: iface, Metric: metric, Protocol: "static"})
		if err != nil {
			return Reference{}, err
		}
		kept = append(kept, b)
	}
	f.RouteTable = kept
	return Reference{Ref: disk.ID()}, nil
}
func (f FakeNetwork) ServiceVersion(ctx context.Context, action string) (string, error) {
	defer f.locked("serviceVersion")()
	b, err := json.Marshal(f.NetworkConfig)
	if err != nil {
		return "", err
	}
	return hash(f.Versions["host"] + action + string(b)), nil
}
func (f FakeNetwork) UpdateService(ctx context.Context, action string, fields map[string]string) (Reference, error) {
	if err := authorize(ctx, action, "host"); err != nil {
		return Reference{}, err
	}
	defer f.locked("updateService")()
	return f.change("host", func() {
		for k, v := range fields {
			f.NetworkConfig[action+"."+k] = v
		}
	})
}
func (f FakeNetwork) RuleVersion(ctx context.Context) (string, error) {
	return f.Version(ctx, "host")
}
func (f FakeNetwork) NetworkRuleStatus(ctx context.Context) (Fields, error) {
	defer f.locked("networkRules")()
	values := map[string]string{}
	for k, v := range f.NetworkConfig {
		if strings.HasPrefix(k, "saved.") || strings.HasPrefix(k, "running.") || k == "reboot_required" {
			values[k] = v
		}
	}
	values["boot_id"] = f.Versions["host"]
	return Fields{values}, nil
}
func (f FakeNetwork) UpdateRules(ctx context.Context, names, macs []string) (Reference, error) {
	if e := authorize(ctx, "network.interface_rules.update", "host"); e != nil {
		return Reference{}, e
	}
	defer f.locked("updateRules")()
	if len(names) != len(macs) {
		return Reference{}, ErrNotApplied
	}
	return f.change("host", func() {
		for i, name := range names {
			f.NetworkConfig["saved."+name] = macs[i]
		}
		f.NetworkConfig["reboot_required"] = "true"
	})
}

func (f FakeNetwork) CertificateVersion(ctx context.Context) (string, error) {
	return f.Version(ctx, "host")
}
func (f FakeNetwork) UpdateCertificate(ctx context.Context, secret string) (Reference, error) {
	if e := authorize(ctx, tlsAction, "host"); e != nil {
		return Reference{}, e
	}
	leaf, e := checkedPair([]byte(secret))
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.locked("updateCertificate")()
	return f.change("host", func() { f.NetworkConfig["tls.fingerprint"] = disk.Hash(leaf.Raw) })
}
func (f FakeNetwork) TailscaleVersion(ctx context.Context) (string, error) {
	return f.Version(ctx, "host")
}
func (f FakeNetwork) InstallTailscale(ctx context.Context) (Reference, error) {
	if e := authorize(ctx, tailscaleInstall, "host"); e != nil {
		return Reference{}, e
	}
	defer f.locked("installTailscale")()
	return f.change("host", func() { f.Installed["tailscale"] = true })
}
func (f FakeNetwork) SSHVersion(ctx context.Context) (string, error) { return f.Version(ctx, "host") }
func (f FakeNetwork) UpdateSSH(ctx context.Context, enabled bool, port int) (Reference, error) {
	if e := authorize(ctx, sshAction, "host"); e != nil {
		return Reference{}, e
	}
	defer f.locked("updateSSH")()
	return f.change("host", func() {
		f.NetworkConfig["ssh.enabled"] = strconv.FormatBool(enabled)
		f.NetworkConfig["ssh.port"] = strconv.Itoa(port)
	})
}
func (f FakeNetwork) ProxyVersion(ctx context.Context) (string, error) { return f.Version(ctx, "host") }
func (f FakeNetwork) UpdateProxy(ctx context.Context, slot int, fields map[string]string, secret string) (Reference, error) {
	if err := authorize(ctx, outgoingProxyAction, "host"); err != nil {
		return Reference{}, err
	}
	defer f.locked("updateProxy")()
	return f.change("host", func() {
		for k, v := range fields {
			f.NetworkConfig["proxy."+strconv.Itoa(slot)+"."+k] = v
		}
	})
}

type fakeManagementStage struct {
	owner, proofHash, state string
	expires                 time.Time
	before                  map[string]string
}

func (f FakeNetwork) ManagementVersion(ctx context.Context) (string, error) {
	return f.Version(ctx, "host")
}
func (f FakeNetwork) StageManagement(ctx context.Context, owner, id string, updates map[string]string, origin string) (ManagementStage, error) {
	if e := authorize(ctx, managementAction, "host"); e != nil {
		return ManagementStage{}, e
	}
	defer f.locked("stageManagement")()
	for _, s := range f.networkManagement {
		if s.state == "pending" && time.Now().Before(s.expires) {
			return ManagementStage{}, ErrNotApplied
		}
	}
	if f.networkManagement == nil {
		f.networkManagement = map[string]*fakeManagementStage{}
	}
	if f.networkManagement[id] != nil {
		return ManagementStage{}, ErrNotApplied
	}
	proof := f.ManagementClientProof
	if proof == "" {
		proof = disk.ID()
	}
	stage := &fakeManagementStage{owner, hash(proof), "pending", time.Now().UTC().Add(120 * time.Second), maps.Clone(f.NetworkConfig)}
	if _, e := f.change("host", func() {
		maps.Copy(f.NetworkConfig, updates)
		f.networkManagement[id] = stage
	}); e != nil {
		return ManagementStage{}, e
	}
	return ManagementStage{ID: id, URL: strings.TrimSuffix(origin, "/") + "/plugins/unraid-cli/management-confirm/" + id + ".php", ExpiresAt: stage.expires}, nil
}
func (f FakeNetwork) ManagementStageStatus(ctx context.Context, owner, id string) (string, Reference, error) {
	defer f.locked("stageStatus")()
	s := f.networkManagement[id]
	if s == nil || s.owner != owner {
		return "unknown", Reference{}, nil
	}
	if s.state == "pending" && !time.Now().Before(s.expires) {
		s.state = "rolled_back"
		f.NetworkConfig = maps.Clone(s.before)
	}
	if s.state == "pending" {
		return s.state, Reference{}, nil
	}
	return s.state, Reference{Ref: id}, nil
}
func (f FakeNetwork) ConfirmManagement(ctx context.Context, owner, id, proof string) (Reference, error) {
	if e := authorize(ctx, managementConfirm, "host"); e != nil {
		return Reference{}, e
	}
	defer f.locked("confirmManagement")()
	s := f.networkManagement[id]
	if s == nil || s.owner != owner || s.state != "pending" || !time.Now().Before(s.expires) || s.proofHash != hash(proof) {
		return Reference{}, ErrNotApplied
	}
	s.state = "confirmed"
	return Reference{Ref: id}, nil
}
func (f FakeNetwork) WireGuardVersion(ctx context.Context, key string) (string, error) {
	defer f.locked("wgVersion")()
	name, ok := strings.CutPrefix(key, "tunnel:")
	if !ok || !validWGName(name) {
		return "", errTarget
	}
	return hash(key + ":" + f.Versions[key]), nil
}
func (f FakeNetwork) ChangeWireGuard(ctx context.Context, action, id string, w WireGuardChange) (Reference, error) {
	key := "tunnel:" + id
	if e := authorize(ctx, action, key); e != nil {
		return Reference{}, e
	}
	defer f.locked("changeWireGuard")()
	exists := f.Versions[key] != ""
	switch action {
	case wgImport:
		if exists {
			return Reference{}, ErrNotApplied
		}
		d, err := parseWGImport(w.Config)
		if err != nil {
			return Reference{}, ErrNotApplied
		}
		f.NetworkConfig[key+".address"] = d.address.String()
		f.NetworkConfig[key+".port"] = strconv.Itoa(d.port)
		f.NetworkConfig[key+".public_key"] = d.publicKey
		f.NetworkConfig[key+".imported"] = "true"
		for _, p := range d.peers {
			f.NetworkConfig[key+".peer."+p.key] = p.ips[0].String()
		}
	case "network.wireguard.tunnel.create":
		if exists {
			return Reference{}, ErrNotApplied
		}
		f.NetworkConfig[key+".address"] = w.Address
		f.NetworkConfig[key+".port"] = strconv.Itoa(w.ListenPort)
	case "network.wireguard.tunnel.update":
		if !exists {
			return Reference{}, ErrNotApplied
		}
		f.NetworkConfig[key+".port"] = strconv.Itoa(w.ListenPort)
	case "network.wireguard.tunnel.delete":
		if !exists || !w.Confirm {
			return Reference{}, ErrNotApplied
		}
		for field := range f.NetworkConfig {
			if strings.HasPrefix(field, key+".peer.") && f.NetworkConfig[key+".imported"] != "true" {
				return Reference{}, ErrNotApplied
			}
		}
		delete(f.Versions, key)
		for field := range f.NetworkConfig {
			if strings.HasPrefix(field, key+".") {
				delete(f.NetworkConfig, field)
			}
		}
		return Reference{Ref: id}, nil
	case "network.wireguard.peer.add":
		if !exists || f.NetworkConfig[key+".peer."+w.PublicKey] != "" {
			return Reference{}, ErrNotApplied
		}
		f.NetworkConfig[key+".peer."+w.PublicKey] = w.AllowedIP
	case "network.wireguard.peer.delete":
		if !exists || f.NetworkConfig[key+".peer."+w.PublicKey] != w.AllowedIP {
			return Reference{}, ErrNotApplied
		}
		delete(f.NetworkConfig, key+".peer."+w.PublicKey)
	default:
		return Reference{}, ErrNotApplied
	}
	f.Versions[key] = disk.ID()
	return Reference{Ref: f.Versions[key]}, nil
}
func (f FakeNetwork) WirelessVersion(ctx context.Context, key string) (string, error) {
	return f.Version(ctx, key)
}
func (f FakeNetwork) UpdateWireless(ctx context.Context, id string, enabled bool, region, ssid string) (Reference, error) {
	key := "interface:" + id
	if e := authorize(ctx, wirelessAction, key); e != nil {
		return Reference{}, e
	}
	defer f.locked("updateWireless")()
	return f.change(key, func() {
		f.NetworkConfig[key+".enabled"] = strconv.FormatBool(enabled)
		if region != "" {
			f.NetworkConfig[key+".region"] = region
		}
		if ssid != "" {
			f.NetworkConfig[key+".ssid"] = ssid
		}
	})
}
func (f FakeNetwork) ADVersion(ctx context.Context, domain string) (string, error) {
	return f.Version(ctx, "host")
}
func (f FakeNetwork) ChangeAD(ctx context.Context, action, realm, account, secret string) (Reference, error) {
	if e := authorize(ctx, action, "host"); e != nil {
		return Reference{}, e
	}
	if secret == "" || !adAccount.MatchString(account) {
		return Reference{}, ErrNotApplied
	}
	defer f.locked("changeAD")()
	member := f.NetworkConfig["AD.member"]
	if action == adJoin && member != "" || action == adLeave && member != realm {
		return Reference{}, ErrNotApplied
	}
	ref, err := f.change("host", func() {
		if action == adJoin {
			f.NetworkConfig["AD.member"] = realm
		} else {
			delete(f.NetworkConfig, "AD.member")
		}
	})
	if err == nil {
		ref.Values = map[string]string{"machine_account": "removed", "webui_state": "not_joined"}
		if action == adJoin {
			ref.Values = map[string]string{"machine_account": "joined", "webui_state": "joined"}
		}
	}
	return ref, err
}

func (f FakeNetwork) ProvisionCertificateVersion(ctx context.Context) (string, error) {
	return f.Version(ctx, "host")
}
func (f FakeNetwork) ProvisionCertificate(ctx context.Context) (Reference, error) {
	if e := authorize(ctx, "network.tls_certificate.provision", "host"); e != nil {
		return Reference{}, e
	}
	defer f.locked("provisionCertificate")()
	op := "initial"
	if f.NetworkConfig["tls.official.fingerprint"] != "" {
		op = "renew"
	}
	fingerprint := hash(disk.ID())
	ref, e := f.change("host", func() { f.NetworkConfig["tls.official.fingerprint"] = fingerprint })
	if e != nil {
		return ref, e
	}
	return Reference{Ref: "sha256:" + fingerprint, Values: map[string]string{"operation": op, "expires": f.Clock.Add(90 * 24 * time.Hour).UTC().Format(time.RFC3339), "ssl_mode": "no", "served": "true", "default_redirect": "false"}}, nil
}
