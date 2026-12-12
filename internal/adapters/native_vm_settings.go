package adapters

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func (n NativeVMs) libvirtService() (string, error) {
	b, e := os.ReadFile(n.vmPath("/var/run/libvirt/libvirtd.pid"))
	if errors.Is(e, os.ErrNotExist) {
		return "stopped", nil
	}
	if e != nil {
		return "", e
	}
	pid, e := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 32)
	if e != nil || pid <= 1 {
		return "", errTarget
	}
	p := n.vmPath("/proc/" + strconv.FormatUint(pid, 10) + "/exe")
	exe, e := os.Readlink(p)
	if errors.Is(e, os.ErrNotExist) {
		return "stopped", nil
	}
	if e != nil {
		return "", e
	}
	if filepath.Base(exe) != "libvirtd" {
		return "stopped", nil
	}
	return "running", nil
}

var vmSettings = map[string]string{"service": "SERVICE", "disable_start": "DISABLE", "shutdown_mode": "HOSTSHUTDOWN", "shutdown_timeout": "TIMEOUT", "usage": "USAGE", "usage_timer": "USAGETIMER", "console": "CONSOLE", "rdp": "RDPOPT"}

func (n NativeVMs) settingsGeneration(ctx context.Context, in map[string]any) (string, error) {
	cfg, e := regular(n.vmPath("/boot/config/domain.cfg"))
	if e != nil {
		return "", e
	}
	array, e := regular(n.vmPath("/var/local/emhttp/var.ini"))
	if e != nil {
		return "", e
	}
	state := parseINI(string(array))[""]["fsState"]
	if state != "Started" && state != "Stopped" {
		return "", errTarget
	}
	service, e := n.libvirtService()
	if e != nil {
		return "", e
	}
	if service == "running" && in["service"] == "disable" {
		ids, e := n.tool.run(ctx, virsh, "list", "--uuid")
		if e != nil || ids != "" {
			return "", errTarget
		}
	}
	return hash(string(cfg) + "\x00" + state + "\x00" + service), nil
}
func (n NativeVMs) changeSettings(ctx context.Context, in map[string]any) (Reference, error) {
	changes := map[string]string{}
	for k, native := range vmSettings {
		switch v := in[k].(type) {
		case string:
			changes[native] = v
		case float64:
			changes[native] = strconv.Itoa(int(v))
		}
	}
	path := n.vmPath("/boot/config/domain.cfg")
	if _, e := saveConfig(path, changes); e != nil {
		return Reference{}, e
	}
	if _, e := n.tool.run(ctx, "/usr/local/sbin/emcmd", "cmdStatus=Apply"); e != nil {
		return Reference{}, e
	}
	after, e := regular(path)
	if e != nil {
		return Reference{}, e
	}
	cfg := parseINI(string(after))[""]
	for k, v := range changes {
		if actual, ok := cfg[k]; !ok || actual != v {
			return Reference{}, errTarget
		}
	}
	array, e := regular(n.vmPath("/var/local/emhttp/var.ini"))
	if e != nil {
		return Reference{}, e
	}
	fs := parseINI(string(array))[""]["fsState"]
	desired := "stopped"
	if cfg["SERVICE"] == "enable" && fs == "Started" {
		desired = "running"
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	for {
		got, e := n.libvirtService()
		if e != nil {
			return Reference{}, e
		}
		if got == desired {
			changes["observed_service"] = got
			changes["array_state"] = fs
			return vmReceipt(hash(string(after)), changes), nil
		}
		select {
		case <-ctx.Done():
			return Reference{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (n NativeVMs) console(ctx context.Context, id, host string) (Reference, string, error) {
	if !catalog.ValidWebUIHost(host) {
		return Reference{}, "", ErrNotApplied
	}
	d, _, e := n.readXML(ctx, id)
	if e != nil {
		return Reference{}, "", e
	}
	if len(d.Graphics) != 1 {
		return Reference{}, "", ErrNotApplied
	}
	g := d.Graphics[0]
	params := url.Values{"autoconnect": {"true"}, "host": {host}}
	port := g.Port
	if port <= 0 || port > 65535 {
		return Reference{}, "", ErrNotApplied
	}
	switch g.Protocol {
	case "vnc":
		if g.Websocket <= 0 || g.Websocket > 65535 {
			return Reference{}, "", ErrNotApplied
		}
		// noVNC constructs its ws/wss URL from the hostname first, then
		// assigns the WebGUI port and resolves "./" plus the proxy path.
		authority := url.URL{Host: host}
		webPort := authority.Port()
		params.Set("host", strings.TrimSuffix(host, ":"+webPort))
		params.Set("port", webPort)
		params.Set("path", "wsproxy/"+strconv.Itoa(g.Websocket)+"/")
		params.Set("resize", "scale")
	case "spice":
		params.Set("vmname", d.Name)
		params.Set("port", "/wsproxy/"+strconv.Itoa(port)+"/")
	default:
		return Reference{}, "", ErrNotApplied
	}
	state, e := n.tool.run(ctx, virsh, "domstate", id)
	if e != nil || state != "running" {
		return Reference{}, "", ErrNotApplied
	}
	path := "/plugins/dynamix.vm.manager/" + g.Protocol + ".html?" + params.Encode()
	version := hash(strings.Join([]string{id, d.Instance, strconv.Itoa(g.Port), path}, "\x00"))
	return vmReceipt(id, map[string]string{"webui_path": path, "protocol": g.Protocol, "authentication": "webui_session"}), version, nil
}
