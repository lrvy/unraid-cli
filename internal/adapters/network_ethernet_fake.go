package adapters

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

func (f FakeNetwork) EthernetVersion(ctx context.Context, key string) (string, error) {
	return f.Version(ctx, key)
}

func (f FakeNetwork) ChangeEthernet(ctx context.Context, action, iface string, change EthernetChange) (Reference, error) {
	key := "interface:" + iface
	if e := authorize(ctx, action, key); e != nil {
		return Reference{}, e
	}
	defer f.locked("changeEthernet")()
	vlan := key + ".vlan." + strconv.Itoa(change.VLAN)
	switch action {
	case ethernetUpdate:
		if !change.Confirm || change.Address == "" && change.MTU == 0 {
			return Reference{}, ErrNotApplied
		}
	case vlanAdd:
		if f.NetworkConfig[vlan] != "" {
			return Reference{}, ErrNotApplied
		}
	case vlanRemove:
		if !change.Confirm || f.NetworkConfig[vlan] == "" {
			return Reference{}, ErrNotApplied
		}
	default:
		return Reference{}, ErrNotApplied
	}
	return f.change(key, func() {
		switch action {
		case ethernetUpdate:
			if change.Address != "" {
				f.NetworkConfig[key+".address"] = change.Address
			}
			if change.MTU != 0 {
				f.NetworkConfig[key+".mtu"] = strconv.Itoa(change.MTU)
			}
		case vlanAdd:
			address := change.Address
			if address == "" {
				address = "enabled"
			}
			f.NetworkConfig[vlan] = address
		case vlanRemove:
			delete(f.NetworkConfig, vlan)
		}
	})
}
func (f FakeNetwork) TopologyVersion(ctx context.Context, action, iface string, previous, members []string) (string, error) {
	keys, e := catalog.NetworkTopologyTargets(action, iface, previous, members)
	if e != nil {
		return "", e
	}
	defer f.locked("topologyVersion")()
	if f.NetworkConfig[keys[1]+".members"] != strings.Join(previous, " ") {
		return "", errTarget
	}
	state := map[string]string{}
	for _, k := range keys {
		state[k] = f.Versions[k]
	}
	b, e := json.Marshal(state)
	return hash(string(b)), e
}
func (f FakeNetwork) UpdateTopology(ctx context.Context, action, iface string, previous, members []string, mode int) (Reference, error) {
	keys, e := catalog.NetworkTopologyTargets(action, iface, previous, members)
	if e != nil {
		return Reference{}, e
	}
	if e = authorize(ctx, action, keys...); e != nil {
		return Reference{}, e
	}
	defer f.locked("updateTopology")()
	if f.NetworkConfig[keys[1]+".members"] != strings.Join(previous, " ") {
		return Reference{}, ErrNotApplied
	}
	for _, k := range keys {
		if f.Fail[k] {
			return Reference{}, ErrNotApplied
		}
	}
	for _, k := range keys {
		f.Versions[k] = disk.ID()
	}
	f.NetworkConfig[keys[1]+".members"] = strings.Join(members, " ")
	if action == bondAction {
		f.NetworkConfig[keys[1]+".mode"] = strconv.Itoa(mode)
	}
	return Reference{Ref: f.Versions[keys[1]]}, nil
}
func (f FakeNetwork) ExtraVersion(ctx context.Context) (string, error) {
	return f.Version(ctx, "host")
}
func (f FakeNetwork) UpdateExtra(ctx context.Context, include, exclude []string) (Reference, error) {
	if e := authorize(ctx, extraAction, "host"); e != nil {
		return Reference{}, e
	}
	defer f.locked("updateExtra")()
	return f.change("host", func() {
		f.NetworkConfig["extra.include"] = strings.Join(include, " ")
		f.NetworkConfig["extra.exclude"] = strings.Join(exclude, " ")
	})
}
