package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

type pinMount struct {
	Type, Name, Driver, Source, Destination, Mode, Propagation string
	RW                                                         bool
}

type pinDetails struct {
	ID    string
	State struct {
		Pid                      int
		Status, StartedAt        string
		Paused, Restarting, Dead bool
	}
	Mounts []pinMount
}

func pinEngineRead(ctx context.Context, d *Docker, path string, v any) error {
	r, err := d.engine(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(v)
}
func pinContainerDetails(ctx context.Context, d *Docker, id string) (pinDetails, error) {
	var v pinDetails
	err := pinEngineRead(ctx, d, "/containers/"+id+"/json", &v)
	if err != nil || v.ID != id {
		return v, errTarget
	}
	slices.SortFunc(v.Mounts, func(a, b pinMount) int { return strings.Compare(a.Destination, b.Destination) })
	return v, nil
}
func cleanPinLayer(ctx context.Context, d *Docker, id string) error {
	var changes []json.RawMessage
	if err := pinEngineRead(ctx, d, "/containers/"+id+"/changes", &changes); err != nil {
		return err
	}
	if len(changes) > 0 {
		return errors.New("container writable layer has changes")
	}
	return nil
}
func pinSiblingDigest(ctx context.Context, d *Docker, id, name, stage string) (string, error) {
	var all []struct{ ID string }
	if err := pinEngineRead(ctx, d, "/containers/json?all=true", &all); err != nil {
		return "", err
	}
	found := false
	peers := map[string]string{}
	for _, entry := range all {
		if !fullContainerID.MatchString(entry.ID) {
			return "", errTarget
		}
		if entry.ID == id {
			found = true
			continue
		}
		if entry.ID == stage {
			continue
		}
		if _, ok := peers[entry.ID]; ok {
			return "", errTarget
		}
		v, err := d.findDeployment(ctx, entry.ID)
		if err != nil {
			return "", err
		}
		// A container can point to a peer by immutable ID or by name. Replacing
		// the original would silently invalidate shared namespaces or mounts.
		for _, key := range []string{"NetworkMode", "PidMode", "IpcMode"} {
			var value string
			_ = json.Unmarshal(v.HostConfig[key], &value)
			if dep, ok := strings.CutPrefix(value, "container:"); ok && pinDependsOn(dep, id, name) {
				return "", errTarget
			}
		}
		for _, key := range []string{"Links", "VolumesFrom"} {
			var deps []string
			if raw := v.HostConfig[key]; len(raw) > 0 && json.Unmarshal(raw, &deps) != nil {
				return "", errTarget
			}
			for _, entry := range deps {
				dep, _, _ := strings.Cut(entry, ":")
				if pinDependsOn(dep, id, name) {
					return "", errTarget
				}
			}
		}
		peers[entry.ID] = storageDigest([]any{v, v.Runtime})
	}
	if !found {
		return "", errTarget
	}
	return storageDigest(peers), nil
}
func pinDependsOn(ref, id, name string) bool {
	ref = strings.TrimPrefix(ref, "/")
	return ref == name || len(ref) >= 12 && strings.HasPrefix(id, ref)
}

func (n NativeHardware) pinCgroup(id string, pid int) (string, string, error) {
	if !fullContainerID.MatchString(id) || pid <= 0 {
		return "", "", errTarget
	}
	p, err := file(n.hwPath("/proc/" + strconv.Itoa(pid) + "/cgroup"))
	if err != nil {
		return "", "", err
	}
	var group string
	for _, line := range strings.Split(p, "\n") {
		if path, ok := strings.CutPrefix(line, "0::"); ok {
			if group != "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
				return "", "", errTarget
			}
			group = path
		}
	}
	base := filepath.Base(group)
	if base != id && base != "docker-"+id+".scope" {
		return "", "", errors.New("PID lacks an identifiable Docker cgroup v2 path")
	}
	path := filepath.Join(n.hwPath("/sys/fs/cgroup"), group)
	read := func(dir, f string, allowEmpty bool) (string, error) {
		raw, e := file(filepath.Join(dir, f))
		if e != nil {
			return "", e
		}
		cpus, e := cpuList(raw)
		if e != nil || len(cpus) == 0 && !allowEmpty {
			return "", errTarget
		}
		return canonicalCPUs(cpus), nil
	}
	cpus, err := read(path, "cpuset.cpus", true)
	if err != nil {
		return "", "", err
	}
	effective, err := read(path, "cpuset.cpus.effective", false)
	if err != nil {
		return "", "", err
	}
	parent, err := read(filepath.Dir(path), "cpuset.cpus.effective", false)
	if err != nil {
		return "", "", err
	}
	if cpus == "" && effective != parent {
		return "", "", errors.New("container effective CPU set differs from parent")
	}
	return cpus, effective, nil
}

func pinImageName(raw string) string {
	if imageID.MatchString(raw) || strings.Contains(raw, "@") || strings.Contains(raw[strings.LastIndex(raw, "/")+1:], ":") {
		return raw
	}
	return raw + ":latest"
}

type pinRecreation struct {
	spec                      deploySpec
	cfg                       powerFile
	next                      []byte
	siblings, mounts, version string
	cpus                      string
}

func pinSupportedContainer(v deployedContainer, details pinDetails) (string, error) {
	if details.State.Status != "running" || details.State.Paused || details.State.Restarting || details.State.Dead {
		return "", errTarget
	}
	var auto bool
	if raw := v.HostConfig["AutoRemove"]; len(raw) > 0 && (json.Unmarshal(raw, &auto) != nil || auto) {
		return "", errTarget
	}
	// tmpfs data and the writable layer cannot be carried into a new ID.
	for _, m := range details.Mounts {
		if m.Type != "bind" && m.Type != "volume" || m.Source == "" || m.Destination == "" || m.Type == "volume" && m.Name == "" {
			return "", errTarget
		}
	}
	for _, key := range []string{"Tmpfs", "VolumesFrom", "Links"} {
		raw := string(v.HostConfig[key])
		if raw != "" && raw != "null" && raw != "{}" && raw != "[]" {
			return "", errTarget
		}
	}
	for _, key := range []string{"PidMode", "IpcMode", "UTSMode"} {
		var mode string
		if raw := v.HostConfig[key]; len(raw) > 0 && (json.Unmarshal(raw, &mode) != nil || strings.HasPrefix(mode, "container:")) {
			return "", errTarget
		}
	}
	var ports map[string][]struct{ HostPort string }
	if raw := v.HostConfig["PortBindings"]; len(raw) > 0 && json.Unmarshal(raw, &ports) != nil {
		return "", errTarget
	}
	for _, bindings := range ports {
		for _, p := range bindings {
			if p.HostPort == "" || p.HostPort == "0" {
				return "", errTarget
			}
		}
	}
	var publishAll bool
	if raw := v.HostConfig["PublishAllPorts"]; len(raw) > 0 && (json.Unmarshal(raw, &publishAll) != nil || publishAll) {
		return "", errTarget
	}
	var mode string
	if json.Unmarshal(v.HostConfig["NetworkMode"], &mode) != nil || !slices.Contains([]string{"default", "bridge", "none"}, mode) || len(v.NetworkSettings.Networks) != 1 {
		return "", errTarget
	}
	for key, network := range v.NetworkSettings.Networks {
		if key != mode && !(mode == "default" && key == "bridge") {
			return "", errTarget
		}
		var ep struct {
			IPAMConfig     json.RawMessage
			DriverOpts     map[string]string
			Aliases, Links []string
		}
		if json.Unmarshal(network, &ep) != nil || len(ep.Aliases)+len(ep.Links)+len(ep.DriverOpts) > 0 || len(ep.IPAMConfig) > 0 && string(ep.IPAMConfig) != "null" {
			return "", errTarget
		}
	}
	return mode, nil
}
func (n NativeHardware) inspectPinRecreation(ctx context.Context, d *Docker, id, name, stage string) (pinRecreation, error) {
	var st pinRecreation
	if !fullContainerID.MatchString(id) || !dockerName.MatchString(name) {
		return st, errTarget
	}
	v, err := d.findDeployment(ctx, id)
	if err != nil || v.Name != "/"+name || v.Config.Labels["net.unraid.docker.managed"] != "dockerman" && v.Config.Labels[deploymentLabel] != name {
		return st, errTarget
	}
	details, err := pinContainerDetails(ctx, d, id)
	if err != nil {
		return st, err
	}
	mode, err := pinSupportedContainer(v, details)
	if err != nil {
		return st, err
	}
	var rawCPUs string
	if json.Unmarshal(v.HostConfig["CpusetCpus"], &rawCPUs) != nil || rawCPUs == "" {
		return st, errTarget
	}
	configured, err := cpuList(rawCPUs)
	if err != nil {
		return st, err
	}
	pinned, effective, err := n.pinCgroup(id, details.State.Pid)
	if err != nil || pinned != canonicalCPUs(configured) || pinned == "" {
		return st, errTarget
	}
	st.cpus = pinned
	if err = cleanPinLayer(ctx, d, id); err != nil {
		return st, err
	}
	cfg, pin, insert, err := n.pinTemplate(name)
	if err != nil || !cfg.exists {
		return st, errTarget
	}
	st.cfg = cfg
	end := insert
	if pin != nil {
		insert, end = pin.start, pin.end
	}
	st.next, err = powerXMLChanges(cfg.bytes, []powerXMLEdit{{insert, end, "<CPUset></CPUset>"}})
	if err != nil {
		return st, err
	}
	var tmpl userTemplate
	var flags struct{ ExtraParams string }
	if xml.Unmarshal(cfg.bytes, &flags) != nil || strings.Contains(flags.ExtraParams, "--cpuset-cpus") {
		return st, errTarget
	}
	if xml.Unmarshal(cfg.bytes, &tmpl) != nil || tmpl.Name != name {
		return st, errTarget
	}
	var ref string
	if json.Unmarshal(v.Runtime["Image"], &ref) != nil || ref == "" || pinImageName(ref) != pinImageName(tmpl.Repository) {
		return st, errTarget
	}
	image, err := d.image(ctx, pinImageName(ref))
	if err != nil || image.ID != v.Image {
		return st, errTarget
	}
	tmpl.Network = mode
	st.spec = deploySpec{Container: v, Template: tmpl, Image: image, preservePinRuntime: true}
	st.mounts = storageDigest(details.Mounts)
	st.siblings, err = pinSiblingDigest(ctx, d, id, name, stage)
	if err != nil {
		return st, err
	}
	st.version = storageDigest([]any{v, v.Runtime, details.State, st.mounts, pinned, effective, st.siblings, cfg.path, hash(string(cfg.bytes))})
	return st, nil
}
func (n NativeHardware) preparePinRecreation(ctx context.Context, id, name string) (powerOperation, error) {
	d := NewDocker(n.hwPath("/var/run/docker.sock"))
	defer d.client.CloseIdleConnections()
	return n.prepareDockerPinRecreation(ctx, d, id, name)
}
func (n NativeHardware) prepareDockerPinRecreation(ctx context.Context, d *Docker, id, name string) (powerOperation, error) {
	before, err := n.inspectPinRecreation(ctx, d, id, name, "")
	if err != nil {
		return powerOperation{}, err
	}
	return powerOperation{before.version, func(ctx context.Context) (map[string]any, error) {
		defer d.client.CloseIdleConnections()
		if err := authorize(ctx, hwPin, id, "template:"+name); err != nil {
			return nil, ErrNotApplied
		}
		st, err := n.inspectPinRecreation(ctx, d, id, name, "")
		if err != nil || st.version != before.version {
			return nil, ErrNotApplied
		}
		return n.swapPinnedContainer(ctx, d, st)
	}}, nil
}

func samePinRuntime(want, got map[string]json.RawMessage) bool {
	if len(want) != len(got) {
		return false
	}
	for k, v := range want {
		if !sameDockerJSON(v, got[k]) {
			return false
		}
	}
	return true
}

// Docker may materialize the unset OOM-killer flag when it creates or starts
// a container. Every other unchanged host field must match in both directions.
func samePinHostConfig(want, got map[string]json.RawMessage, replacing bool) bool {
	checked := 0
	for k, value := range want {
		if replacing && (k == "Mounts" || k == "CpusetCpus") {
			continue
		}
		if !sameDockerHostField(k, value, got[k]) {
			return false
		}
		checked++
	}
	count := len(got)
	if replacing {
		for _, k := range []string{"Mounts", "CpusetCpus"} {
			if _, ok := got[k]; ok {
				count--
			}
		}
	}
	return checked == count
}

func (n NativeHardware) verifyRestoredPin(ctx context.Context, d *Docker, st pinRecreation) error {
	old := st.spec.Container
	v, err := d.findDeployment(ctx, old.ID)
	if err != nil || v.State.Status != "running" || v.Name != old.Name || v.Image != old.Image || !samePinRuntime(old.Runtime, v.Runtime) || !samePinHostConfig(old.HostConfig, v.HostConfig, false) {
		return errors.New("original container runtime was not restored")
	}
	p, err := pinContainerDetails(ctx, d, old.ID)
	if err != nil || storageDigest(p.Mounts) != st.mounts {
		return errors.New("original mounts were not restored")
	}
	pinned, _, err := n.pinCgroup(old.ID, p.State.Pid)
	if err != nil || pinned != st.cpus {
		return errors.New("original CPU affinity was not restored")
	}
	return nil
}

func (n NativeHardware) rollBackPin(ctx context.Context, d *Docker, st pinRecreation, newID, stage, backup string, originalTouched, templateWritten bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	var problems []error
	old := st.spec.Container
	name := strings.TrimPrefix(old.Name, "/")
	if templateWritten {
		t, err := readPowerFile(st.cfg.path, false)
		switch {
		case err != nil:
			problems = append(problems, err)
		case bytes.Equal(t.bytes, st.next):
			problems = append(problems, t.write(st.cfg.bytes))
		case !bytes.Equal(t.bytes, st.cfg.bytes):
			problems = append(problems, errors.New("Docker Manager template changed independently"))
		}
	}
	current, err := d.findDeployment(ctx, newID)
	if err != nil && !errors.Is(err, errEngineAbsent) {
		return errors.Join(append(problems, err, errors.New("replacement state unavailable during recovery"))...)
	}
	if err == nil && current.Name != old.Name && current.Name != "/"+stage {
		return errors.Join(append(problems, errors.New("replacement renamed independently during recovery"))...)
	}
	if err == nil {
		if current.State.Status == "running" {
			stopErr := d.deployState(ctx, newID, "stop", "exited")
			current, err = d.findDeployment(ctx, newID)
			if err != nil || current.State.Status != "exited" {
				return errors.Join(append(problems, stopErr, errors.New("original retained until replacement stop is confirmed"))...)
			}
		}
		if current.State.Status != "exited" && current.State.Status != "created" {
			return errors.Join(append(problems, errors.New("replacement is not quiescent"))...)
		}
		// Preserve a replacement that acquired writable-layer data. Release its
		// former application name to let the original return to service.
		if clean := cleanPinLayer(ctx, d, newID); clean == nil {
			remove := d.Change(ctx, newID, "remove")
			if _, e := d.findDeployment(ctx, newID); !errors.Is(e, errEngineAbsent) {
				problems = append(problems, remove, errors.New("replacement cleanup unconfirmed"))
			}
		} else {
			if current.Name == old.Name {
				problems = append(problems, d.renameDeployment(ctx, newID, stage))
			}
			problems = append(problems, fmt.Errorf("replacement %s retained for writable-layer recovery", newID))
		}
	}
	if !originalTouched {
		return errors.Join(problems...)
	}
	current, err = d.findDeployment(ctx, old.ID)
	if err != nil {
		return errors.Join(append(problems, errors.New("original container unavailable during recovery"))...)
	}
	if current.Name == "/"+backup {
		problems = append(problems, d.renameDeployment(ctx, old.ID, name))
	}
	current, err = d.findDeployment(ctx, old.ID)
	if err != nil || current.Name != old.Name {
		return errors.Join(append(problems, errors.New("original container name unavailable during recovery"))...)
	}
	if current.State.Status != "running" {
		problems = append(problems, d.deployState(ctx, old.ID, "start", "running"))
	}
	problems = append(problems, n.verifyRestoredPin(ctx, d, st))
	return errors.Join(problems...)
}

func (n NativeHardware) pinReplacement(ctx context.Context, d *Docker, st pinRecreation, newID string) (string, error) {
	v, err := d.findDeployment(ctx, newID)
	old := st.spec.Container
	if err != nil || newID == old.ID || v.Name != old.Name || v.Image != old.Image || v.State.Status != "running" || !samePinRuntime(old.Runtime, v.Runtime) || !maps.Equal(v.Config.Labels, old.Config.Labels) {
		return "", errors.New("replacement runtime failed verification")
	}
	var cpus *string
	if json.Unmarshal(v.HostConfig["CpusetCpus"], &cpus) != nil || cpus == nil || *cpus != "" {
		return "", errTarget
	}
	if !samePinHostConfig(old.HostConfig, v.HostConfig, true) {
		return "", errors.New("replacement host configuration differs")
	}
	p, err := pinContainerDetails(ctx, d, newID)
	if err != nil || p.State.Status != "running" || p.State.Dead || p.State.Paused || p.State.Restarting || storageDigest(p.Mounts) != st.mounts {
		return "", errors.New("replacement state or mounts differ")
	}
	configured, effective, err := n.pinCgroup(newID, p.State.Pid)
	if err != nil || configured != "" {
		return "", errors.New("replacement did not inherit its parent CPU set")
	}
	return effective, nil
}
func (n NativeHardware) swapPinnedContainer(ctx context.Context, d *Docker, st pinRecreation) (map[string]any, error) {
	old := st.spec.Container
	name := strings.TrimPrefix(old.Name, "/")
	stage, backup := "unraid-cli-pin-new-"+disk.ID(), "unraid-cli-pin-old-"+disk.ID()
	fresh, err := d.createDeployment(ctx, st.spec, stage)
	if err != nil {
		return nil, err
	}
	originalTouched, templateWritten := false, false
	rollback := func(reason error) (map[string]any, error) {
		restored := n.rollBackPin(ctx, d, st, fresh.ID, stage, backup, originalTouched, templateWritten)
		return nil, errors.Join(reason, restored)
	}
	now, err := n.inspectPinRecreation(ctx, d, old.ID, name, fresh.ID)
	if err != nil || now.version != st.version {
		return rollback(errors.New("original container or sibling generation changed during staging"))
	}
	originalTouched = true
	if err = d.deployState(ctx, old.ID, "stop", "exited"); err != nil {
		return rollback(err)
	}
	if err = cleanPinLayer(ctx, d, old.ID); err != nil {
		return rollback(err)
	}
	if err = d.renameDeployment(ctx, old.ID, backup); err != nil {
		return rollback(err)
	}
	if err = d.renameDeployment(ctx, fresh.ID, name); err != nil {
		return rollback(err)
	}
	if err = d.deployState(ctx, fresh.ID, "start", "running"); err != nil {
		return rollback(err)
	}
	effective, err := n.pinReplacement(ctx, d, st, fresh.ID)
	if err != nil {
		return rollback(err)
	}
	siblings, err := pinSiblingDigest(ctx, d, old.ID, name, fresh.ID)
	if err != nil || siblings != st.siblings {
		return rollback(errors.New("sibling containers changed"))
	}
	templateWritten = true
	if err = st.cfg.write(st.next); err != nil {
		return rollback(err)
	}
	template, pin, _, err := n.pinTemplate(name)
	if err != nil || !template.exists || template.path != st.cfg.path || !bytes.Equal(template.bytes, st.next) || pin == nil || pin.value != "" {
		return rollback(errors.New("Docker Manager template did not retain inherited affinity"))
	}
	survivor, err := d.findDeployment(ctx, old.ID)
	if err != nil || survivor.Name != "/"+backup || survivor.State.Status != "exited" || survivor.Image != old.Image {
		return rollback(errors.New("backup container changed"))
	}
	if err = cleanPinLayer(ctx, d, old.ID); err != nil {
		return rollback(err)
	}
	effective, err = n.pinReplacement(ctx, d, st, fresh.ID)
	if err != nil {
		return rollback(err)
	}
	removal := d.Change(ctx, old.ID, "remove")
	_, exists := d.findDeployment(ctx, old.ID)
	if exists == nil {
		return rollback(errors.Join(removal, errors.New("old container remains present")))
	}
	if !errors.Is(exists, errEngineAbsent) {
		return nil, errors.New("old container removal unconfirmed")
	}
	final, err := n.pinReplacement(ctx, d, st, fresh.ID)
	if err != nil {
		return nil, err
	}
	if final != effective {
		return nil, errors.New("effective CPUs changed before final readback")
	}
	scan, err := pinSiblingDigest(ctx, d, fresh.ID, name, "")
	if err != nil || scan != st.siblings {
		return nil, errors.New("sibling container read-back differs")
	}
	template, pin, _, err = n.pinTemplate(name)
	if err != nil || template.path != st.cfg.path || !bytes.Equal(template.bytes, st.next) || pin == nil || pin.value != "" {
		return nil, errors.New("final Docker Manager template differs")
	}
	return map[string]any{"target": old.ID, "saved": "", "live": "", "template_managed": true, "old_id": old.ID, "new_id": fresh.ID, "mounts_digest": st.mounts, "siblings_digest": scan, "template_digest": hash(string(template.bytes)), "effective_cpus": final, "inherited": true}, nil
}
