package adapters

import (
	"context"
	"encoding/json"
	"github.com/lrvy/unraid-cli/internal/disk"
)

type NativeNetwork struct{}

const ident = "/boot/config/ident.cfg"

func (NativeNetwork) Interfaces(ctx context.Context) (List[json.RawMessage], error) {
	return ipJSON(ctx, "address")
}
func (NativeNetwork) Routes(ctx context.Context) (List[json.RawMessage], error) {
	return ipJSON(ctx, "route")
}
func (NativeNetwork) Version(ctx context.Context, key string) (string, error) {
	if key != "host" {
		return "", errTarget
	}
	b, e := regular(ident)
	return disk.Hash(b), e
}
func (NativeNetwork) Settings(ctx context.Context) (Fields, error) {
	b, e := regular(ident)
	if e != nil {
		return Fields{}, e
	}
	s, e := file("/var/local/emhttp/network.ini")
	out := Fields{map[string]string{"hostname": parseINI(string(b))[""]["NAME"]}}
	for nic, v := range parseINI(s) {
		for k, x := range selected(v, "IPADDR", "GATEWAY", "NETMASK").Values {
			out.Values[nic+"."+k] = x
		}
	}
	return out, e
}
func (NativeNetwork) Hostname(ctx context.Context, name string) (Reference, error) {
	if e := authorize(ctx, "network.settings.update", "host"); e != nil {
		return Reference{}, e
	}
	if !safe(name) {
		return Reference{}, errTarget
	}
	return saveConfig(ident, map[string]string{"NAME": name})
}
