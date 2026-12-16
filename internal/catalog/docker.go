package catalog

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"net/netip"
	"slices"
	"strings"
)

var dockerName = pattern(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,126}$`)
var dockerImageID = pattern(`^sha256:[0-9a-f]{64}$`)
var dockerImageRef = pattern(`^([a-z0-9]+([.-][a-z0-9]+)*(:[0-9]{1,5})?/)?([a-z0-9]+([_.-]+[a-z0-9]+)*/)*[a-z0-9]+([_.-]+[a-z0-9]+)*(:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}|@sha256:[0-9a-f]{64})$`)

func dockerManagementActions() []Action {
	type props = map[string]Schema
	var actions []Action
	add := func(id, effect, kind string, fields props, required []string, out Schema, evidence string, requires ...string) {
		if effect != "read" {
			out = runSchema(Object(props{"ref": Str}, "ref"))
		}
		actions = append(actions, Action{ID: id, Effect: effect, Target: kind, Input: Object(fields, required...), Output: out, Evidence: evidence, Requires: requires, Preflight: effect != "read"})
	}
	texts := Schema{Type: "array", Items: &Str}
	image := Object(props{"id": dockerImageID, "tags": texts, "digests": texts}, "id", "tags", "digests")
	containerID := pattern("^[0-9a-f]{64}$")
	inspectState := Object(props{
		"Status": Str, "Running": Bool, "Paused": Bool, "Restarting": Bool, "StartedAt": Str, "FinishedAt": Str,
	}, "Status", "Running", "Paused", "Restarting", "StartedAt", "FinishedAt")
	inspect := Object(props{
		"Id": containerID, "Name": Str, "Image": Str, "State": inspectState, "Created": Str, "Platform": Str,
	}, "Id", "Name", "Image", "State", "Created")
	const inspectSummary = "Allowlisted container summary for the authorized immutable ID"
	add("docker.container.inspect", "read", "container", props{"target": containerID}, []string{"target"}, inspect, inspectSummary, "docker_socket")
	actions[len(actions)-1].Summary = inspectSummary
	volume := Object(props{"name": dockerName, "driver": Str, "scope": Str, "created_at": Str}, "name", "driver", "scope", "created_at")
	add("docker.volume.list", "read", "volume", props{"target": dockerName}, nil, Object(props{"items": {Type: "array", Items: &volume}}, "items"), "Engine volume name, driver, scope and creation time", "docker_socket")
	for _, verb := range []string{"create", "remove"} {
		add("docker.volume."+verb, "write", "volume", props{"target": dockerName}, []string{"target"}, Schema{}, "Verify new local volume creation marker or absence after non-forced deletion", "docker_socket")
	}
	containerRow := Object(props{"id": pattern("^[0-9a-f]{64}$"), "name": Str, "image": Str, "state": Str, "status": Str}, "id", "name", "image", "state", "status")
	add("docker.container.list", "read", "host", props{"target": pattern("^host$")}, nil, Object(props{"items": {Type: "array", Items: &containerRow}}, "items"), "Engine container inventory: full ID, name, image, state and status for every container", "docker_socket")
	add("docker.image.list", "read", "image", props{"target": dockerImageID}, nil, Object(props{"items": {Type: "array", Items: &image}}, "items"), "Engine image IDs, tags and repository digests", "docker_socket")
	add("docker.image.remove", "write", "image", props{"target": dockerImageID}, []string{"target"}, Schema{}, "Non-forced image deletion and Engine 404 for the same digest", "docker_socket")
	add("docker.image.pull", "exec", "image", props{"target": dockerImageRef}, []string{"target"}, Schema{}, "Pull stream completed and immutable image inspected by exact reference", "docker_socket")
	add("docker.autostart.update", "write", "container", props{"target": pattern("^[0-9a-f]{64}$"), "enabled": Bool, "wait_seconds": {Type: "integer", Maximum: 86400}}, []string{"target", "enabled"}, Schema{}, "Read back unraid-autostart entry, delay and Engine container identity", "docker_socket")
	add("docker.template.catalog.list", "read", "template-source", props{"target": pattern(`^[A-Za-z0-9_][A-Za-z0-9 _./-]{0,245}\.xml$`)}, nil, Object(props{"items": texts}, "items"), "Relative XML paths in the DockerMan downloaded repository tree", "/boot/config/plugins")
	add("docker.template.list", "read", "template", props{"target": dockerName}, nil, Object(props{"items": texts}, "items"), "DockerMan user-template names", "/boot/config/plugins")
	add("docker.template.save", "write", "template", dockerTemplateSaveFields(), []string{"target"}, Schema{}, "Digest of the saved typed user template", "/boot/config/plugins")
	add("docker.template.delete", "write", "template", props{"target": dockerName}, []string{"target"}, Schema{}, "Removed user template with no matching container and verified file absence", "/boot/config/plugins", "docker_socket")
	add("docker.container.create", "write", "template", props{"target": dockerName, "start": Bool}, []string{"target"}, Schema{}, "Read back created container name, full ID, image, ownership and requested state", "docker_socket", "/boot/config/plugins")
	add("docker.container.update", "write", "container", props{"target": containerID}, []string{"target"}, Schema{}, "Verified replacement ID and image; retained the original until state readback", "docker_socket", "/boot/config/plugins")
	add("docker.container.update_image", "exec", "container", props{"target": containerID, "networks": {Type: "array", Items: &dockerName, MaxItems: maxExplicitTargets - 1}}, []string{"target"}, Schema{}, "Verified replacement ID, image and retained network attachments", "docker_socket", "/boot/config/plugins")
	serviceFields := props{
		"target":                pattern("^host$"),
		"enabled":               Bool,
		"stop_timeout":          {Type: "integer", Minimum: 1, Maximum: 9999},
		"pid_limit":             {Type: "integer", Minimum: 1, Maximum: 9999999},
		"log_rotation":          Bool,
		"log_size":              pattern("^(10m|20m|50m|100m|500m|1g)$"),
		"log_files":             {Type: "integer", Minimum: 1, Maximum: 3},
		"preserve_networks":     Bool,
		"data_root_mode":        pattern("^(btrfs|xfs|folder)$"),
		"data_root_path":        Str,
		"image_size_gb":         {Type: "integer", Minimum: 1, Maximum: 65536},
		"storage_driver":        pattern("^(overlay2|native)$"),
		"appdata_path":          Str,
		"custom_network_driver": pattern("^(ipvlan|macvlan)$"),
		"host_access":           Bool,
	}
	add("docker.settings.update", "write", "host", serviceFields, nil, Schema{}, "Docker config readback, emcmd apply and observed daemon state", "/boot/config", "emcmd", "/var/local/emhttp")
	add(DockerIPAMUpdate, "write", "docker-interface", dockerIPAMFields(), []string{"target", "family", "enabled"}, Schema{}, "Read back the selected interface's DockerMan IPAM fields, file generation and Docker service state", "ip", "/boot/config", "emcmd", "/var/local/emhttp")
	for _, verb := range []string{"create", "update", "delete"} {
		p := props{"target": dockerName}
		r := []string{"target"}
		if verb != "delete" {
			p["subnet"] = Str
			p["gateway"] = Str
			p["internal"] = Bool
			p["ipv6_enabled"] = Bool
			p["ipv6_subnet"] = pattern(`^[0-9a-f:]+/[0-9]+$`)
			p["ipv6_gateway"] = pattern(`^[0-9a-f:]+$`)
			r = append(r, "subnet", "gateway")
		}
		add("docker.network."+verb, "write", "network", p, r, Schema{}, "Read back exact local bridge name, ID and IPAM configuration or verified absence", "docker_socket")
	}
	for _, verb := range []string{"start", "stop", "pause", "unpause"} {
		actions = append(actions, Action{ID: "docker.containers." + verb + "_all", Target: "container", Effect: "write", Input: Object(nil), Output: runSchema(Object(props{"id": pattern("^[0-9a-f]{64}$"), "state": Str, "version": Str, "started_at": Str}, "id", "state", "version")), Evidence: "Revalidated eligible container identities and per-ID Engine state after dispatch", Preflight: true, Requires: []string{"docker_socket"}})
	}
	add("docker.containers.update_all", "exec", "container", props{}, nil, Schema{}, "DockerMan cached update candidates and per-container replacement IDs and pinned remote digest", "docker_socket", "/boot/config/plugins")
	add("docker.containers.rebuild_all", "write", "container", props{"targets": array(containerID, maxExplicitTargets)}, nil, Schema{}, "Verify a new container ID, repaired network namespace or stopped fallback, original absence and retained mounts for each stale dependency", "docker_socket", "/boot/config/plugins")
	// A scoped namespace repair retains its provider grants on the receipt.
	actions[len(actions)-1].Output.Properties["network_providers"] = array(containerID, maxExplicitTargets)
	return actions
}

// ValidDockerBridgeSubnet verifies an IPv4 bridge gateway is a usable host.
func ValidDockerBridgeSubnet(subnet, gateway string) bool {
	p, e := netip.ParsePrefix(subnet)
	g, ge := netip.ParseAddr(gateway)
	if e != nil || ge != nil || !p.Addr().Is4() || !g.Is4() || p.Masked() != p || p.Bits() > 30 || !p.Contains(g) || g == p.Addr() {
		return false
	}
	b := p.Addr().As4()
	ip := g.As4()
	broadcast := binary.BigEndian.Uint32(b[:]) | (^uint32(0) >> p.Bits())
	return binary.BigEndian.Uint32(ip[:]) != broadcast
}
func (a Action) validateDockerInput(m map[string]any) error {
	bad := errors.New("invalid Docker resource or configuration")
	target, _ := m["target"].(string)
	switch a.ID {
	case DockerIPAMUpdate:
		if !validDockerIPAMEdit(m) {
			return bad
		}
	case "docker.settings.update":
		if len(m) == 0 || len(m) == 1 && target != "" {
			return bad
		}
	case "docker.autostart.update":
		wait, _ := m["wait_seconds"].(float64)
		if wait < 0 || !m["enabled"].(bool) && wait != 0 {
			return bad
		}
	case "docker.image.pull":
		if len(target) > 255 || dockerImageID.Valid(target) {
			return bad
		}
	case "docker.template.catalog.list":
		if target != "" && !fs.ValidPath(target) {
			return bad
		}
	case "docker.template.save":
		if !validDockerTemplateEdit(m) {
			return bad
		}
	case "docker.network.create", "docker.network.update", "docker.network.delete":
		if target == "bridge" || target == "none" || target == "host" || pattern("^[0-9a-f]{64}$").Valid(target) {
			return bad
		}
		if a.ID != "docker.network.delete" && !DockerBridgeConfigFromInput(m).Valid() {
			return bad
		}
	}
	return nil
}
func (a Action) dockerNamedResource() bool {
	return a.Domain() == "docker" && (a.Target == "docker-interface" || a.Target == "template-source" || a.Target == "image" || a.Target == "template" || a.Target == "network" || a.Target == "volume")
}
func (a Action) dockerScope(key string) bool {
	id, ok := strings.CutPrefix(key, a.Target+":")
	if !ok {
		return false
	}
	if a.Target == "docker-interface" {
		return ValidDockerIPAMInterface(id)
	}
	return a.Input.Properties["target"].Valid(id)
}

func validImageNetwork(name string) bool {
	switch name {
	case "bridge", "default", "host", "none":
		return false
	}
	return dockerName.Valid(name) && !pattern("^[0-9a-f]{64}$").Valid(name)
}

// Normalize the network set before the gateway hashes the request for plans and replays.
func imageUpdateTargets(input M) ([]string, error) {
	target := input["target"].(string)
	values, _ := input["networks"].([]any)
	if len(values) == 0 {
		delete(input, "networks")
		return []string{target}, nil
	}
	names := make([]string, len(values))
	for i, v := range values {
		name := v.(string)
		if !validImageNetwork(name) {
			return nil, errors.New("invalid image update network")
		}
		names[i] = name
	}
	slices.Sort(names)
	if len(slices.Compact(names)) != len(values) {
		return nil, errors.New("duplicate image update network")
	}
	targets := []string{target}
	for i, name := range names {
		values[i] = name
		targets = append(targets, "network:"+name)
	}
	return targets, nil
}
