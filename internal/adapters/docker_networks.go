package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

type engineNetwork struct {
	ID, Name, Driver, Scope                               string
	Internal, EnableIPv6, Attachable, Ingress, ConfigOnly bool
	EnableIPv4                                            *bool // Absent on older Engine APIs; IPv4 was always enabled.
	ConfigFrom                                            struct{ Network string }
	IPAM                                                  struct {
		Driver  string
		Options map[string]string
		Config  []struct {
			Subnet, Gateway, IPRange string
			AuxiliaryAddresses       map[string]string
		}
	}
	Containers      map[string]json.RawMessage
	Labels, Options map[string]string
}

func dockerNetworkName(name string) bool {
	return dockerName.MatchString(name) && name != "host" && name != "bridge" && name != "none" && !fullContainerID.MatchString(name)
}

func (d *Docker) network(ctx context.Context, name string) (engineNetwork, error) {
	var n engineNetwork
	if !dockerNetworkName(name) {
		return n, errTarget
	}
	r, e := d.engine(ctx, http.MethodGet, "/networks/"+name, nil)
	if e != nil {
		return n, e
	}
	defer r.Body.Close()
	if e = json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&n); e != nil {
		return n, e
	}
	if n.Name != name || !fullContainerID.MatchString(n.ID) || n.Driver != "bridge" || n.Scope != "local" {
		return n, errTarget
	}
	return n, nil
}

// Local bridge IPAM is immutable. Save both effective subnets and gateways
// even when Docker originally allocated them. Reject state that our create
// request could not reproduce, including configurations inherited by name.
func (n engineNetwork) bridgeConfig() (catalog.DockerBridgeConfig, error) {
	c := catalog.DockerBridgeConfig{Internal: &n.Internal, IPv6Enabled: &n.EnableIPv6}
	if (n.EnableIPv4 != nil && !*n.EnableIPv4) || n.Attachable || n.Ingress || n.ConfigOnly || n.ConfigFrom.Network != "" ||
		n.IPAM.Driver != "default" || len(n.Options)+len(n.Labels)+len(n.IPAM.Options) != 0 {
		return c, errTarget
	}
	for _, entry := range n.IPAM.Config {
		p, err := netip.ParsePrefix(entry.Subnet)
		if err != nil || entry.Gateway == "" || entry.IPRange != "" || len(entry.AuxiliaryAddresses) != 0 {
			return c, errTarget
		}
		if p.Addr().Is4() {
			if c.Subnet != "" {
				return c, errTarget
			}
			c.Subnet, c.Gateway = entry.Subnet, entry.Gateway
		} else {
			if c.IPv6Subnet != "" {
				return c, errTarget
			}
			c.IPv6Subnet, c.IPv6Gateway = entry.Subnet, entry.Gateway
		}
	}
	if (c.IPv6Subnet != "") != n.EnableIPv6 || !c.Valid() {
		return c, errTarget
	}
	return c, nil
}

func networkSnapshot(name, action string, n engineNetwork, err error) (string, error) {
	if action == "docker.network.create" && errors.Is(err, errEngineAbsent) {
		return hash("absent:" + name), nil
	}
	if err != nil || len(n.Containers) != 0 {
		return "", errTarget
	}
	switch action {
	case "docker.network.update":
		if _, err := n.bridgeConfig(); err != nil {
			return "", err
		}
	case "docker.network.delete":
	default:
		return "", errTarget
	}
	b, _ := json.Marshal(n)
	return hash(string(b)), nil
}

func (d *Docker) NetworkVersion(ctx context.Context, name, action string) (string, error) {
	n, err := d.network(ctx, name)
	return networkSnapshot(name, action, n, err)
}

func bridgeIPv6Enabled(c catalog.DockerBridgeConfig) bool {
	if c.IPv6Enabled != nil {
		return *c.IPv6Enabled
	}
	return c.IPv6Subnet != ""
}

func bridgeIsInternal(c catalog.DockerBridgeConfig) bool {
	return c.Internal != nil && *c.Internal
}

// An omitted IPv6 gateway or prefix may be selected by the Engine, but the
// observed pair must pass the same address and family checks as explicit input.
func bridgeMatches(want, got catalog.DockerBridgeConfig) bool {
	return bridgeIsInternal(want) == bridgeIsInternal(got) && want.Subnet == got.Subnet && want.Gateway == got.Gateway &&
		bridgeIPv6Enabled(want) == bridgeIPv6Enabled(got) &&
		(want.IPv6Subnet == "" || want.IPv6Subnet == got.IPv6Subnet) &&
		(want.IPv6Gateway == "" || want.IPv6Gateway == got.IPv6Gateway)
}

func (d *Docker) createNetwork(ctx context.Context, name string, c catalog.DockerBridgeConfig) (Reference, error) {
	pools := []map[string]string{{"Subnet": c.Subnet, "Gateway": c.Gateway}}
	if c.IPv6Subnet != "" {
		v6 := map[string]string{"Subnet": c.IPv6Subnet}
		if c.IPv6Gateway != "" {
			v6["Gateway"] = c.IPv6Gateway
		}
		pools = append(pools, v6)
	}
	body := map[string]any{"Name": name, "Driver": "bridge", "CheckDuplicate": true, "Internal": bridgeIsInternal(c),
		"EnableIPv4": true, "EnableIPv6": bridgeIPv6Enabled(c), "IPAM": map[string]any{"Driver": "default", "Config": pools}}
	b, _ := json.Marshal(body)
	r, err := d.engine(ctx, http.MethodPost, "/networks/create", bytes.NewReader(b))
	if err != nil {
		return Reference{}, err
	}
	defer r.Body.Close()
	var created struct{ ID string }
	if err = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&created); err != nil || !fullContainerID.MatchString(created.ID) {
		return Reference{}, errTarget
	}
	n, err := d.network(ctx, name)
	if err == nil && n.ID == created.ID {
		actual, err := n.bridgeConfig()
		if err == nil && bridgeMatches(c, actual) {
			return Reference{Ref: n.ID}, nil
		}
	}
	// A successful POST followed by an incomplete or mismatched readback must
	// not strand our replacement. Never remove a new owner of the same name.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	candidate, err := d.network(cleanup, name)
	if err == nil && candidate.ID == created.ID && len(candidate.Containers) == 0 {
		err = d.removeNetwork(cleanup, candidate)
	}
	return Reference{}, errors.Join(errors.New("could not verify created bridge configuration"), err)
}

func (d *Docker) removeNetwork(ctx context.Context, n engineNetwork) error {
	r, err := d.engine(ctx, http.MethodDelete, "/networks/"+n.ID, nil)
	if err != nil {
		return err
	}
	r.Body.Close()
	if _, err = d.network(ctx, n.Name); !errors.Is(err, errEngineAbsent) {
		return errTarget
	}
	return nil
}

func (d *Docker) ChangeNetwork(ctx context.Context, action, name string, desired catalog.DockerBridgeConfig, approvedVersion string) (Reference, error) {
	if approvedVersion == "" || !dockerNetworkName(name) || authorize(ctx, action, "network:"+name) != nil {
		return Reference{}, ErrNotApplied
	}
	switch action {
	case "docker.network.create", "docker.network.update":
		if !desired.Valid() {
			return Reference{}, ErrNotApplied
		}
	case "docker.network.delete":
		if desired != (catalog.DockerBridgeConfig{}) {
			return Reference{}, ErrNotApplied
		}
	default:
		return Reference{}, ErrNotApplied
	}
	n, err := d.network(ctx, name)
	observed, err := networkSnapshot(name, action, n, err)
	if err != nil || observed != approvedVersion {
		return Reference{}, ErrNotApplied
	}
	switch action {
	case "docker.network.create":
		return d.createNetwork(ctx, name, desired)
	case "docker.network.delete":
		if err := d.removeNetwork(ctx, n); err != nil {
			return Reference{}, err
		}
		return Reference{Ref: "absent:" + n.ID}, nil
	}
	old, err := n.bridgeConfig()
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	if desired.Internal == nil {
		desired.Internal = old.Internal
	}
	// Existing IPv4-only clients may edit a dual-stack bridge. Preserve its
	// allocated IPv6 addresses unless explicitly replacing or disabling IPv6.
	if n.EnableIPv6 && (desired.IPv6Enabled == nil || *desired.IPv6Enabled) {
		if desired.IPv6Subnet == "" {
			desired.IPv6Subnet = old.IPv6Subnet
		}
		if desired.IPv6Subnet == old.IPv6Subnet && desired.IPv6Gateway == "" {
			desired.IPv6Gateway = old.IPv6Gateway
		}
	}
	if bridgeMatches(desired, old) {
		return Reference{Ref: n.ID}, nil
	}
	if err = d.removeNetwork(ctx, n); err == nil {
		var ref Reference
		if ref, err = d.createNetwork(ctx, name, desired); err == nil {
			return ref, nil
		}
	}
	// A lost DELETE response can also leave the old name absent. Recheck
	// independently of caller cancellation, then restore its exact effective
	// IPv4 and IPv6 ranges. Never replace a concurrently created network.
	restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if _, probe := d.network(restore, name); errors.Is(probe, errEngineAbsent) {
		_, restoreErr := d.createNetwork(restore, name, old)
		return Reference{}, errors.Join(err, restoreErr)
	}
	return Reference{}, err
}
