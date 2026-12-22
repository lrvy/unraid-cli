package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

const imageUpdateAction = "docker.container.update_image"

// ErrImageNetworkScope means the declared custom-network participants do not
// match the container's actual endpoints. Callers must not expose network names.
var ErrImageNetworkScope = errors.New("image update network scope mismatch")

// ErrContainerExists means a create was planned for a container name that is
// already in use. Callers map it to a conflict instead of a backend failure.
var ErrContainerExists = errors.New("container name already exists")

const deploymentLabel = "io.github.lrvy.unraid-cli.template"

type deployedContainer struct {
	ID, Name, Image string
	State           struct{ Status, StartedAt, FinishedAt string }
	Config          struct{ Labels map[string]string }
	Runtime         map[string]json.RawMessage `json:"-"`
	HostConfig      map[string]json.RawMessage
	NetworkSettings struct{ Networks map[string]json.RawMessage }
	Mounts          []struct {
		Type, Name, Source, Destination string
		RW                              bool
	}
}

func (d *Docker) findDeployment(ctx context.Context, key string) (deployedContainer, error) {
	var v deployedContainer
	if !dockerName.MatchString(key) {
		return v, errTarget
	}
	r, e := d.engine(ctx, http.MethodGet, "/containers/"+url.PathEscape(key)+"/json", nil)
	if e != nil {
		return v, e
	}
	defer r.Body.Close()
	var b json.RawMessage
	if e = json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&b); e != nil {
		return v, e
	}
	var raw struct{ Config map[string]json.RawMessage }
	if e = json.Unmarshal(b, &v); e != nil {
		return v, e
	}
	if e = json.Unmarshal(b, &raw); e != nil {
		return v, e
	}
	v.Runtime = raw.Config
	if !fullContainerID.MatchString(v.ID) || !imageID.MatchString(v.Image) || !dockerName.MatchString(strings.TrimPrefix(v.Name, "/")) {
		return v, errTarget
	}
	if fullContainerID.MatchString(key) {
		if key != v.ID {
			return v, errTarget
		}
	} else if v.Name != "/"+key {
		return v, errTarget
	}
	return v, nil
}

func (d *Docker) readUserTemplate(name string) (userTemplate, []byte, error) {
	var tmpl userTemplate
	path, e := d.templateFile(name)
	if e != nil {
		return tmpl, nil, e
	}
	b, ok, e := dockerFile(path)
	if e != nil || !ok || xml.Unmarshal(b, &tmpl) != nil || tmpl.Name != name {
		return tmpl, nil, errTarget
	}
	if !strings.Contains(tmpl.Repository[strings.LastIndex(tmpl.Repository, "/")+1:], ":") {
		tmpl.Repository += ":latest"
	}
	if !imageRef.MatchString(tmpl.Repository) || len(tmpl.Repository) > 255 {
		return tmpl, nil, errTarget
	}
	return tmpl, b, nil
}

// Only deploy templates whose complete runtime settings are understood.
func (d *Docker) deploymentTemplate(name string) (userTemplate, string, error) {
	return d.validatedDeploymentTemplate(name, false)
}

func (d *Docker) validatedDeploymentTemplate(name string, rebuild bool) (userTemplate, string, error) {
	tmpl, b, e := d.readUserTemplate(name)
	if e != nil {
		return tmpl, "", errTarget
	}
	var raw struct {
		Children []struct {
			XMLName  xml.Name
			Body     string     `xml:",innerxml"`
			Text     string     `xml:",chardata"`
			Children []struct{} `xml:",any"`
		} `xml:",any"`
	}
	if e = xml.Unmarshal(b, &raw); e != nil {
		return tmpl, "", e
	}
	seen := map[string]bool{}
	for _, node := range raw.Children {
		k := node.XMLName.Local
		if seen[k] && k != "Config" {
			return tmpl, "", errTarget
		}
		seen[k] = true
		switch k {
		case "Config", "CPUset", "Memory", "WebUI", "Icon", "Name", "Network", "Repository", "Registry", "Support", "Project", "ReadMe", "Overview", "Category", "TemplateURL", "DateInstalled", "DonateText", "DonateLink", "Requires", "Shell":
		case "PostArgs":
			// DockerMan appends this text after the image reference as the
			// container command (docker create <image> <PostArgs>).
			if len(node.Children) != 0 || len(node.Text) > 4096 || !catalog.ValidTemplateText(node.Text) {
				return tmpl, "", errTarget
			}
		case "ExtraParams":
			if strings.TrimSpace(node.Body) != "" {
				if len(node.Children) != 0 {
					return tmpl, "", errTarget
				}
				// Rebuild accepts only the one typed namespace option; other
				// deployments accept only a typed restart policy. Arbitrary
				// docker flags are never replayed.
				if peer := rebuildNetworkOption(node.Text); peer != "" {
					if !rebuild || strings.HasPrefix(tmpl.Network, "container:") {
						return tmpl, "", errTarget
					}
					tmpl.Network = "container:" + peer
				} else if policy, err := templateRestartPolicy(node.Text); err != nil || policy == nil {
					return tmpl, "", errTarget
				}
			}
		case "Privileged", "TailscaleEnabled":
			if node.Body != "" && node.Body != "false" {
				return tmpl, "", errTarget
			}
		default:
			if node.Body != "" && !strings.HasPrefix(k, "Tailscale") {
				return tmpl, "", errTarget
			}
		}
	}
	if tmpl.Network != "bridge" && tmpl.Network != "none" && tmpl.Network != "host" && !(rebuild && dockerName.MatchString(strings.TrimPrefix(tmpl.Network, "container:")) && strings.HasPrefix(tmpl.Network, "container:")) {
		return tmpl, "", errTarget
	}
	if e = tmpl.engineConfig(map[string]json.RawMessage{}, map[string]json.RawMessage{}, map[string]string{}); e != nil {
		return tmpl, "", e
	}
	return tmpl, disk.Hash(b), nil
}

type deploySpec struct {
	Container          deployedContainer
	Template           userTemplate
	Image              DockerImage
	Version            string
	imageNetworks      *imageNetworks
	rebuildPeer        string
	rebuildProvider    string
	rebuildDetached    bool
	fromTemplate       bool
	preservePinRuntime bool // Preserve all live labels and the configured image reference during CPU re-creation.
}

func (d *Docker) deployment(ctx context.Context, action, target string) (deploySpec, error) {
	var s deploySpec
	s.fromTemplate = action != "docker.container.update_image"
	name := target
	var e error
	if action != "docker.container.create" {
		if !fullContainerID.MatchString(target) {
			return s, errTarget
		}
		s.Container, e = d.findDeployment(ctx, target)
		if e != nil {
			return s, e
		}
		name = strings.TrimPrefix(s.Container.Name, "/")
		if (s.Container.Config.Labels[deploymentLabel] != name && s.Container.Config.Labels["net.unraid.docker.managed"] != "dockerman") || (s.Container.State.Status != "running" && s.Container.State.Status != "exited" && s.Container.State.Status != "created") {
			return s, errTarget
		}
		var autoRemove bool
		_ = json.Unmarshal(s.Container.HostConfig["AutoRemove"], &autoRemove)
		if autoRemove {
			return s, errTarget
		}
		for _, m := range s.Container.Mounts {
			if m.Destination == "" || (m.Type != "bind" && m.Type != "volume" && m.Type != "tmpfs") || m.Type == "volume" && m.Name == "" {
				return s, errTarget
			}
		}
		networks := s.Container.NetworkSettings.Networks
		var networkKeys []string
		if action == imageUpdateAction {
			networkKeys = []string{target}
			for name := range networks {
				if name != "none" && name != "default" && name != "bridge" && name != "host" {
					networkKeys = append(networkKeys, "network:"+name)
				}
			}
			slices.Sort(networkKeys[1:])
			if g, ok := ctx.Value(grantKey{}).(grant); ok && g.action == action && authorize(ctx, action, networkKeys...) != nil {
				return s, ErrImageNetworkScope
			}
		}
		if action == imageUpdateAction && (len(networkKeys) > 1 || len(networks) > 1) {
			s.imageNetworks, e = d.imageNetworkSnapshot(ctx, s.Container)
			if e == nil && s.Container.State.Status != "running" && s.imageNetworks.hasStatic() {
				e = d.imageStaticAvailable(ctx, s.imageNetworks)
			}
			if e != nil {
				return s, e
			}
		} else {
			if len(networks) > 1 {
				return s, errTarget
			}
			for _, raw := range s.Container.NetworkSettings.Networks {
				var ep struct {
					IPAMConfig json.RawMessage
					DriverOpts map[string]string
					Links      []string
				}
				if json.Unmarshal(raw, &ep) != nil || len(ep.IPAMConfig) > 0 && string(ep.IPAMConfig) != "null" || len(ep.DriverOpts)+len(ep.Links) != 0 {
					return s, errTarget
				}
			}
		}

	} else {
		if fullContainerID.MatchString(name) {
			return s, errTarget
		}
		if _, e = d.findDeployment(ctx, name); e == nil {
			return s, ErrContainerExists
		} else if !errors.Is(e, errEngineAbsent) {
			return s, errTarget
		}
	}
	var fileVersion string
	if action == "docker.container.update_image" {
		var b []byte
		s.Template, b, e = d.readUserTemplate(name)
		if e != nil {
			return s, e
		}
		fileVersion = disk.Hash(b)
		var mode string
		_ = json.Unmarshal(s.Container.HostConfig["NetworkMode"], &mode)
		if mode != "" {
			s.Template.Network = mode
		}
		if s.imageNetworks == nil && s.Template.Network != "none" && s.Template.Network != "bridge" && s.Template.Network != "default" && s.Template.Network != "host" {
			return s, errTarget
		}
	} else {
		s.Template, fileVersion, e = d.validatedDeploymentTemplate(name, action == dockerRebuildAll)
	}
	if e != nil {
		return s, e
	}
	if action == dockerRebuildAll {
		if e = d.resolveRebuildNetwork(ctx, &s); e != nil {
			return s, e
		}
	}
	s.Image, e = d.image(ctx, s.Template.Repository)
	if e != nil {
		return s, e
	}
	b, _ := json.Marshal([]any{s.Container, s.Container.Runtime})
	s.Version = hash(string(b) + ":" + fileVersion)
	if s.imageNetworks != nil {
		b, err := json.Marshal(s.imageNetworks)
		if err != nil {
			return s, err
		}
		s.Version = hash(s.Version + ":" + string(b))
	}
	if action == dockerRebuildAll {
		s.Version = hash(s.Version + ":" + s.Template.Network)
	}
	if action != "docker.container.update_image" {
		s.Version = hash(s.Version + ":" + s.Image.ID)
	}
	return s, nil
}
func (d *Docker) DeploymentVersion(ctx context.Context, action, target string) (string, error) {
	spec, e := d.deployment(ctx, action, target)
	return spec.Version, e
}

// ImageUpdateVersion binds the caller's declared network targets to the
// container before inspecting any other network or the Engine checkpoint.
func (d *Docker) ImageUpdateVersion(ctx context.Context, id string, targets []string) (string, error) {
	if !fullContainerID.MatchString(id) || len(targets) == 0 || targets[0] != id {
		return "", ErrImageNetworkScope
	}
	return d.DeploymentVersion(WithGrant(ctx, imageUpdateAction, targets), imageUpdateAction, id)
}

func (d *Docker) createDeployment(ctx context.Context, s deploySpec, name string) (deployedContainer, error) {
	body := maps.Clone(s.Container.Runtime)
	if body == nil {
		body = map[string]json.RawMessage{}
	}
	host := maps.Clone(s.Container.HostConfig)
	if host == nil {
		host = map[string]json.RawMessage{}
	}
	// In local bridge mode Docker derives an omitted hostname from the new
	// container ID. Replaying the old short ID would publish it in DNSNames.
	engineHostname := s.imageNetworks != nil && sameDockerJSON(body["Hostname"], json.RawMessage(`"`+s.Container.ID[:12]+`"`))
	if engineHostname {
		delete(body, "Hostname")
	}
	if s.rebuildPeer != "" {
		// Engine fills these from the shared namespace at start. Replaying
		// them as user options conflicts with a container-network create.
		delete(body, "Hostname")
		delete(body, "Domainname")
	}
	var binds []string
	_ = json.Unmarshal(host["Binds"], &binds)
	var mounts []map[string]any
	_ = json.Unmarshal(host["Mounts"], &mounts)
	declared := map[string]bool{}
	for _, bind := range binds {
		_, tail, ok := strings.Cut(bind, ":")
		if ok {
			target, _, _ := strings.Cut(tail, ":")
			declared[target] = true
		}
	}
	for _, m := range mounts {
		if target, ok := m["Target"].(string); ok {
			declared[target] = true
		}
	}
	for _, m := range s.Container.Mounts {
		if m.Type == "volume" && !declared[m.Destination] {
			mounts = append(mounts, map[string]any{"Type": "volume", "Source": m.Name, "Target": m.Destination, "ReadOnly": !m.RW})
		}
	}
	if len(mounts) > 0 {
		host["Mounts"], _ = json.Marshal(mounts)
	}
	host["NetworkMode"], _ = json.Marshal(s.Template.Network)
	labels := maps.Clone(s.Container.Config.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	if s.preservePinRuntime {
		host["CpusetCpus"] = json.RawMessage(`""`)
	} else {
		labels["net.unraid.docker.managed"] = "dockerman"
		labels[deploymentLabel] = s.Template.Name
		body["Labels"], _ = json.Marshal(labels)
		body["Image"], _ = json.Marshal(s.Image.ID)
	}
	if s.Container.ID == "" {
		body["Env"], _ = json.Marshal([]string{"HOST_OS=Unraid", "HOST_CONTAINERNAME=" + s.Template.Name})
	}
	if s.fromTemplate {
		if e := s.Template.engineConfig(body, host, labels); e != nil {
			return deployedContainer{}, e
		}
		body["Labels"], _ = json.Marshal(labels)
	}
	body["HostConfig"], _ = json.Marshal(host)
	if s.imageNetworks != nil {
		body["NetworkingConfig"], _ = json.Marshal(s.imageNetworks.createConfig())
	}
	b, _ := json.Marshal(body)
	delete(body, "NetworkingConfig") // A create parameter, verified separately via NetworkSettings.
	r, e := d.engine(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(name), bytes.NewReader(b))
	if e != nil {
		return deployedContainer{}, e
	}
	defer r.Body.Close()
	var created struct{ ID string }
	if e = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&created); e != nil || !fullContainerID.MatchString(created.ID) {
		return deployedContainer{}, errTarget
	}
	if created.ID == s.Container.ID {
		return deployedContainer{}, errTarget
	}
	keep := false
	if s.preservePinRuntime || s.imageNetworks != nil {
		// Even when the request is canceled between create and inspect, its
		// returned immutable ID can be recovered without touching the original.
		defer func() {
			if keep {
				return
			}
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			candidate, err := d.findDeployment(cleanup, created.ID)
			if err == nil && candidate.Name == "/"+name && candidate.State.Status == "created" &&
				(s.imageNetworks == nil || d.withinImageNetworks(cleanup, s.imageNetworks, candidate)) {
				_ = d.Change(cleanup, created.ID, "remove")
			}
		}()
	}
	v, e := d.findDeployment(ctx, created.ID)
	if e != nil || v.Name != "/"+name || v.State.Status != "created" {
		return deployedContainer{}, errTarget
	}
	if !s.preservePinRuntime && s.imageNetworks == nil {
		defer func() {
			if !keep {
				_ = d.Change(ctx, created.ID, "remove")
			}
		}()
	}
	if v.Image != s.Image.ID || !s.preservePinRuntime && v.Config.Labels[deploymentLabel] != s.Template.Name {
		return deployedContainer{}, errTarget
	}
	if s.preservePinRuntime && (!maps.Equal(labels, v.Config.Labels) || !sameDockerJSON(body["Image"], v.Runtime["Image"]) || len(v.Mounts) != len(s.Container.Mounts)) {
		return deployedContainer{}, errTarget
	}
	// Before stopping the original, verify settings that were forwarded to the
	// replacement. Engine-generated mount records are checked separately.
	for k, vv := range body {
		if k == "Image" || k == "Labels" || k == "HostConfig" || k == "Env" {
			continue
		}
		if !sameDockerJSON(vv, v.Runtime[k]) {
			return deployedContainer{}, errTarget
		}
	}
	if value, ok := body["Env"]; ok {
		var expected, actual []string
		if json.Unmarshal(value, &expected) != nil || json.Unmarshal(v.Runtime["Env"], &actual) != nil {
			return deployedContainer{}, errTarget
		}
		for _, entry := range expected {
			if !slices.Contains(actual, entry) {
				return deployedContainer{}, errTarget
			}
		}
	}
	for k, vv := range host {
		if k == "NetworkMode" && s.imageNetworks != nil {
			// The snapshot below checks the primary network's name and full ID.
			// The Engine may return its canonical name for default or an ID.
			continue
		}
		if k == "Mounts" && !s.preservePinRuntime {
			continue
		}
		if !sameDockerHostField(k, vv, v.HostConfig[k]) {
			return deployedContainer{}, errTarget
		}
	}
	for k, value := range labels {
		if v.Config.Labels[k] != value {
			return deployedContainer{}, errTarget
		}
	}
	for _, old := range s.Container.Mounts {
		verified := false
		for _, m := range v.Mounts {
			if m == old {
				verified = true
				break
			}
		}
		if !verified {
			return deployedContainer{}, errTarget
		}
	}
	if engineHostname && !sameDockerJSON(v.Runtime["Hostname"], json.RawMessage(`"`+v.ID[:12]+`"`)) {
		return deployedContainer{}, errTarget
	}
	if s.imageNetworks != nil && !d.sameImageNetworks(ctx, s.imageNetworks, v) {
		return deployedContainer{}, errTarget
	}
	keep = true
	return v, nil
}

func (d *Docker) sameImageNetworks(ctx context.Context, want *imageNetworks, container deployedContainer) bool {
	if len(container.NetworkSettings.Networks) != len(want.Endpoints) || !d.withinImageNetworks(ctx, want, container) {
		return false
	}
	got, err := d.imageNetworkSnapshot(ctx, container)
	return err == nil && want.matches(got)
}

// A partially attached candidate can be removed if every attachment is an
// approved network. Check every name and reported ID before any network GET.
func (d *Docker) withinImageNetworks(ctx context.Context, want *imageNetworks, container deployedContainer) bool {
	if container.NetworkSettings.Networks == nil {
		return false
	}
	var unresolved []string
	for name, raw := range container.NetworkSettings.Networks {
		approved, ok := want.Endpoints[name]
		var endpoint struct{ NetworkID *string }
		if !ok || json.Unmarshal(raw, &endpoint) != nil || endpoint.NetworkID == nil {
			return false
		}
		if *endpoint.NetworkID == "" && container.State.Status != "running" {
			// A stopped container can identify an attachment by name only.
			unresolved = append(unresolved, name)
		} else if *endpoint.NetworkID != approved.NetworkID {
			return false
		}
	}
	for _, name := range unresolved {
		if _, err := d.imageBridge(ctx, name, want.Endpoints[name].NetworkID); err != nil {
			return false
		}
	}
	return true
}

// Engine can report an unset OOM-killer flag after a resource update. On
// creation the same setting is normalized to its default value, false.
func sameDockerHostField(key string, requested, observed json.RawMessage) bool {
	if key == "OomKillDisable" && string(requested) == "null" && string(observed) == "false" {
		return true
	}
	return sameDockerJSON(requested, observed)
}

func sameDockerJSON(a, b json.RawMessage) bool {
	var x, y any
	left, right := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	left.UseNumber()
	right.UseNumber()
	return left.Decode(&x) == nil && right.Decode(&y) == nil && reflect.DeepEqual(x, y)
}
func (d *Docker) renameDeployment(ctx context.Context, id, name string) error {
	r, e := d.engine(ctx, http.MethodPost, "/containers/"+id+"/rename?name="+url.QueryEscape(name), nil)
	if e != nil {
		return e
	}
	r.Body.Close()
	v, e := d.findDeployment(ctx, id)
	if e != nil || v.Name != "/"+name {
		return errTarget
	}
	return nil
}
func (d *Docker) deployState(ctx context.Context, id, verb, state string) error {
	if e := d.Change(ctx, id, verb); e != nil {
		return e
	}
	v, e := d.findDeployment(ctx, id)
	if e != nil || v.State.Status != state {
		return errTarget
	}
	return nil
}
func (d *Docker) Deploy(ctx context.Context, action, target string, start bool, approvedVersion string) (Reference, error) {
	if action == imageUpdateAction {
		g, ok := ctx.Value(grantKey{}).(grant)
		if !ok || g.action != action || len(g.keys) == 0 || g.keys[0] != target {
			return Reference{}, ErrNotApplied
		}
		// deployment checks the remaining keys against the original's network
		// map before reading any other participant or pulling the image.
	} else {
		keys := []string{target}
		if action == "docker.container.create" {
			keys = []string{"template:" + target}
		}
		if authorize(ctx, action, keys...) != nil {
			return Reference{}, ErrNotApplied
		}
	}
	return d.applyDeployment(ctx, action, target, start, "", approvedVersion)
}
func (d *Docker) applyDeployment(ctx context.Context, action, target string, start bool, expectedDigest, approvedVersion string) (Reference, error) {
	switch action {
	case "docker.container.create", "docker.container.update", "docker.container.update_image", dockerRebuildAll:
	default:
		return Reference{}, ErrNotApplied
	}
	s, e := d.deployment(ctx, action, target)
	if e != nil || s.Version != approvedVersion || approvedVersion == "" || (action == dockerRebuildAll && authorize(ctx, action, rebuildKeys(target, s.rebuildProvider)...) != nil) {
		return Reference{}, ErrNotApplied
	}
	if action == "docker.container.create" {
		v, e := d.createDeployment(ctx, s, s.Template.Name)
		if e != nil {
			return Reference{}, e
		}
		if start {
			if e = d.deployState(ctx, v.ID, "start", "running"); e != nil {
				// A create that cannot start leaves a created container under
				// the requested name, which would block every retry with
				// ErrContainerExists. Remove only this operation's ID.
				discard, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
				defer cancel()
				_ = d.Change(discard, v.ID, "remove")
				return Reference{}, e
			}
		}
		return Reference{Ref: v.ID}, nil
	}
	if action == "docker.container.update_image" {
		if _, e = d.pullReference(ctx, s.Template.Repository); e != nil {
			return Reference{}, e
		}
		s.Image, e = d.image(ctx, s.Template.Repository)
		if e != nil {
			return Reference{}, e
		}
		if expectedDigest != "" && !matchesDigest(s.Image, expectedDigest) {
			return Reference{}, errTarget
		}
		if s.Image.ID == s.Container.Image {
			// The pull may have taken minutes. The original could have gained
			// a user-defined bridge even when it began on the default bridge.
			v, err := d.DeploymentVersion(ctx, action, target)
			if err != nil || v != approvedVersion {
				return Reference{}, errTarget
			}
			return Reference{Ref: s.Container.ID}, nil
		}
	}
	// Create and verify the replacement before disturbing the original. Keep
	// the old container and its volumes until the replacement is verified.
	stage := "unraid-cli-new-" + disk.ID()
	backup := "unraid-cli-old-" + disk.ID()
	fresh, e := d.createDeployment(ctx, s, stage)
	if e != nil {
		return Reference{}, e
	}
	still, e := d.deployment(ctx, action, target)
	if e != nil || still.Version != approvedVersion {
		if s.imageNetworks != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			candidate, err := d.findDeployment(cleanup, fresh.ID)
			if err == nil && candidate.Name == "/"+stage && candidate.State.Status == "created" && d.withinImageNetworks(cleanup, s.imageNetworks, candidate) {
				_ = d.Change(cleanup, fresh.ID, "remove")
			}
			if _, err := d.findDeployment(cleanup, fresh.ID); errors.Is(err, errEngineAbsent) {
				return Reference{}, ErrNotApplied
			}
			return Reference{}, errTarget
		}
		if d.Change(ctx, fresh.ID, "remove") == nil {
			if _, err := d.findDeployment(ctx, fresh.ID); errors.Is(err, errEngineAbsent) {
				return Reference{}, ErrNotApplied
			}
		}
		return Reference{}, errTarget
	}
	wasRunning := s.Container.State.Status == "running"
	rollback := func() {
		if s.imageNetworks != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			d.restoreImageNetworkDeployment(cleanup, s, fresh.ID, stage, backup)
			return
		}
		// Only manipulate the two immutable IDs from this operation. Leave a
		// survivor for manual recovery if the original name has been claimed.
		current, err := d.findDeployment(ctx, fresh.ID)
		if err == nil {
			if current.State.Status == "running" {
				_ = d.Change(ctx, fresh.ID, "stop")
			}
			_ = d.Change(ctx, fresh.ID, "remove")
		}
		old, err := d.findDeployment(ctx, s.Container.ID)
		if err != nil {
			return
		}
		if old.Name == "/"+backup {
			if err = d.renameDeployment(ctx, old.ID, s.Template.Name); err != nil {
				return
			}
		}
		if wasRunning {
			_ = d.Change(ctx, old.ID, "start")
		}
	}
	if wasRunning {
		if e = d.deployState(ctx, s.Container.ID, "stop", "exited"); e != nil {
			rollback()
			return Reference{}, e
		}
	}
	if e = d.renameDeployment(ctx, s.Container.ID, backup); e != nil {
		rollback()
		return Reference{}, e
	}
	if e = d.renameDeployment(ctx, fresh.ID, s.Template.Name); e != nil {
		rollback()
		return Reference{}, e
	}
	if wasRunning && !s.rebuildDetached {
		if s.imageNetworks != nil {
			candidate, err := d.findDeployment(ctx, fresh.ID)
			if err != nil || candidate.Name != "/"+s.Template.Name || candidate.State.Status != "created" || !d.sameImageNetworks(ctx, s.imageNetworks, candidate) {
				rollback()
				return Reference{}, errTarget
			}
			if s.imageNetworks.hasStatic() && d.imageStaticAvailable(ctx, s.imageNetworks) != nil {
				rollback()
				return Reference{}, errTarget
			}
		}
		if e = d.deployState(ctx, fresh.ID, "start", "running"); e != nil {
			rollback()
			return Reference{}, e
		}
	}
	if s.imageNetworks != nil {
		// Re-read both immutable IDs. Retain an old container that acquired
		// different endpoints during cutover; its original configuration is recoverable.
		old, oldErr := d.findDeployment(ctx, s.Container.ID)
		wantOldState := s.Container.State.Status
		if wasRunning {
			wantOldState = "exited"
		}
		if !d.matchesImageReplacement(ctx, s, fresh.ID) || oldErr != nil || old.Name != "/"+backup ||
			old.State.Status != wantOldState || !d.sameImageNetworks(ctx, s.imageNetworks, old) {
			rollback()
			return Reference{}, errTarget
		}
	} else {
		v, e := d.findDeployment(ctx, s.Template.Name)
		if e != nil || v.ID != fresh.ID || v.Image != s.Image.ID || (action == dockerRebuildAll && !d.verifyRebuild(ctx, s, v, wasRunning)) {
			rollback()
			return Reference{}, errTarget
		}
	}
	e = d.Change(ctx, s.Container.ID, "remove")
	if s.imageNetworks != nil {
		// Resolve an ambiguous DELETE by checking the original full ID. Once
		// removal committed, the verified candidate is the only recoverable copy.
		readback, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, checkErr := d.findDeployment(readback, s.Container.ID)
		switch {
		case errors.Is(checkErr, errEngineAbsent) && d.matchesImageReplacement(readback, s, fresh.ID):
			return Reference{Ref: fresh.ID}, nil
		case checkErr == nil:
			rollback()
		}
		return Reference{}, errTarget
	}
	if e != nil {
		return Reference{}, e
	}
	if _, e = d.findDeployment(ctx, s.Container.ID); !errors.Is(e, errEngineAbsent) {
		return Reference{}, errTarget
	}
	return Reference{Ref: fresh.ID}, nil
}

func (d *Docker) matchesImageReplacement(ctx context.Context, s deploySpec, id string) bool {
	v, err := d.findDeployment(ctx, id)
	wantState := "created"
	if s.Container.State.Status == "running" {
		wantState = "running"
	}
	if err != nil || v.Name != "/"+s.Template.Name || v.Image != s.Image.ID ||
		v.State.Status != wantState || !d.sameImageNetworks(ctx, s.imageNetworks, v) {
		return false
	}
	// A created candidate has no active endpoints yet. Check a fixed address
	// was not claimed during cutover before discarding its stopped predecessor.
	return wantState == "running" || !s.imageNetworks.hasStatic() || d.imageStaticAvailable(ctx, s.imageNetworks) == nil
}

// Stop and remove only this operation's candidate before returning the original
// to its name and running state. A lost response after an Engine write can
// still be resolved by inspecting the two immutable container IDs.
func (d *Docker) restoreImageNetworkDeployment(ctx context.Context, s deploySpec, fresh, stage, backup string) {
	old, err := d.findDeployment(ctx, s.Container.ID)
	if err != nil || (old.Name != "/"+backup && old.Name != "/"+s.Template.Name) {
		return
	}
	approvedCandidate := func(candidate deployedContainer) bool {
		return (candidate.Name == "/"+stage || candidate.Name == "/"+s.Template.Name) && d.withinImageNetworks(ctx, s.imageNetworks, candidate)
	}
	candidate, err := d.findDeployment(ctx, fresh)
	if err == nil && candidate.State.Status == "running" {
		if !approvedCandidate(candidate) {
			return
		}
		_ = d.Change(ctx, fresh, "stop")
		candidate, err = d.findDeployment(ctx, fresh)
	}
	if err == nil {
		if candidate.State.Status == "running" || !approvedCandidate(candidate) {
			return
		}
		_ = d.Change(ctx, fresh, "remove")
		_, err = d.findDeployment(ctx, fresh)
	}
	if !errors.Is(err, errEngineAbsent) {
		return
	}
	if old.Name == "/"+backup {
		_ = d.renameDeployment(ctx, old.ID, s.Template.Name)
	}
	old, err = d.findDeployment(ctx, s.Container.ID)
	if err != nil || old.Name != "/"+s.Template.Name {
		return
	}
	if s.Container.State.Status == "running" && old.State.Status != "running" {
		if !d.sameImageNetworks(ctx, s.imageNetworks, old) || (s.imageNetworks.hasStatic() && d.imageStaticAvailable(ctx, s.imageNetworks) != nil) {
			return
		}
		_ = d.deployState(ctx, old.ID, "start", "running")
	}
}
