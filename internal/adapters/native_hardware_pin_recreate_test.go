package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

type pinMockContainer struct {
	id, name, image, status string
	pid                     int
	config, host            map[string]any
	mounts                  []pinMount
	changed                 bool
}
type pinEngineFixture struct {
	powerFixture
	d                               *Docker
	h                               NativeHardware
	rows                            map[string]*pinMockContainer
	old, other, fresh, xml          string
	events                          []string
	onAction                        func(string, *pinMockContainer)
	badCgroup, dirtyStop, failStart bool
	failOldRemove, loseOldRemoveAck bool
}

func newPinEngineFixture(t *testing.T) *pinEngineFixture {
	t.Helper()
	f := &pinEngineFixture{powerFixture: newPowerFixture(t), rows: map[string]*pinMockContainer{}, old: strings.Repeat("a", 64), other: strings.Repeat("b", 64), fresh: strings.Repeat("c", 64)}
	f.h = NativeHardware{root: f.root}
	img := "sha256:" + strings.Repeat("2", 64)
	f.xml = "<Container><Name>media</Name><Repository>busybox:latest</Repository><CPUset>1</CPUset><WebUI>keep</WebUI></Container>"
	f.put(pinTemplateDir+"/user-media.xml", f.xml)
	config := map[string]any{"Image": "busybox:latest", "Env": []string{"KEEP=value"}, "Labels": map[string]string{"net.unraid.docker.managed": "dockerman", "custom": "kept"}, "Cmd": []string{"sleep", "infinity"}}
	host := map[string]any{"NetworkMode": "none", "CpusetCpus": "1", "AutoRemove": false, "Binds": []string{"/srv/media:/media:ro", "mydata:/data:rw"}}
	mounts := []pinMount{{Type: "bind", Source: "/srv/media", Destination: "/media", RW: false, Mode: "ro", Propagation: "rprivate"}, {Type: "volume", Name: "mydata", Source: "/var/lib/docker/volumes/mydata/_data", Destination: "/data", Driver: "local", RW: true, Mode: "rw"}}
	f.rows[f.old] = &pinMockContainer{id: f.old, name: "media", status: "running", image: img, pid: 501, config: config, host: host, mounts: mounts}
	f.rows[f.other] = &pinMockContainer{id: f.other, name: "neighbor", status: "running", image: img, pid: 502, config: maps.Clone(config), host: maps.Clone(host)}
	f.put("/sys/fs/cgroup/docker/cpuset.cpus.effective", "0-3\n")
	for _, v := range f.rows {
		f.cgroup(v)
	}
	f.d = fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		path := r.URL.Path
		if path == "/images/busybox:latest/json" {
			return dockerResponse(200, map[string]any{"Id": img, "RepoTags": []string{"busybox:latest"}}), nil
		}
		if path == "/containers/json" {
			var all []map[string]string
			for _, v := range f.rows {
				all = append(all, map[string]string{"Id": v.id})
			}
			return dockerResponse(200, all), nil
		}
		if path == "/containers/create" && r.Method == "POST" {
			var config map[string]any
			if err := json.NewDecoder(r.Body).Decode(&config); err != nil {
				t.Fatal(err)
			}
			host := config["HostConfig"].(map[string]any)
			delete(config, "HostConfig")
			if config["Image"] != "busybox:latest" || host["CpusetCpus"] != "" || config["Labels"].(map[string]any)["custom"] != "kept" {
				t.Fatal("runtime clone lost image, pin or labels")
			}
			fresh := &pinMockContainer{id: f.fresh, status: "created", pid: 503, name: r.URL.Query().Get("name"), image: img, config: config, host: host, mounts: f.createdMounts(host)}
			f.rows[f.fresh] = fresh
			f.record("create", fresh)
			return dockerResponse(201, map[string]string{"Id": fresh.id}), nil
		}
		id, verb, _ := strings.Cut(strings.TrimPrefix(path, "/containers/"), "/")
		v := f.rows[id]
		if v == nil {
			return dockerResponse(404, nil), nil
		}
		if r.Method == "GET" {
			switch verb {
			case "json":
				return dockerResponse(200, map[string]any{"Id": id, "Image": v.image, "Name": "/" + v.name, "State": map[string]any{"Status": v.status, "Pid": v.pid, "StartedAt": "fixture"}, "Config": v.config, "HostConfig": v.host, "Mounts": v.mounts, "NetworkSettings": map[string]any{"Networks": map[string]any{"none": map[string]any{}}}}), nil
			case "changes":
				if v.changed {
					return dockerResponse(200, []map[string]any{{"Path": "/state", "Kind": 1}}), nil
				}
				return dockerResponse(200, []any{}), nil
			}
		}
		if id != f.old && id != f.fresh {
			t.Fatal("modified an unrelated ID")
		}
		switch {
		case r.Method == "POST" && verb == "stop":
			v.status = "exited"
			if v.id == f.old && f.dirtyStop {
				v.changed = true
			}
		case r.Method == "POST" && verb == "rename":
			next := r.URL.Query().Get("name")
			for _, entry := range f.rows {
				if entry.name == next {
					return dockerResponse(409, nil), nil
				}
			}
			v.name = next
		case r.Method == "POST" && verb == "start":
			if v.id == f.fresh && f.failStart {
				return dockerResponse(500, nil), nil
			}
			v.status = "running"
			f.cgroup(v)
		case r.Method == "DELETE":
			if id == f.old && f.failOldRemove {
				return dockerResponse(500, nil), nil
			}
			if v.status == "running" || r.URL.Query().Get("force") != "false" || r.URL.Query().Get("v") != "false" {
				t.Fatal("unsafe removal parameters")
			}
			delete(f.rows, id)
			verb = "remove"
		default:
			t.Fatal("unexpected engine request", r.Method, path)
		}
		f.record(verb, v)
		if verb == "remove" && id == f.old && f.loseOldRemoveAck {
			return nil, errors.New("engine response lost")
		}
		return dockerResponse(204, nil), nil
	})
	return f
}

// Materialize only mounts named in the create request, as Docker does when a
// replacement is created with existing named or anonymous volume state.
func (f *pinEngineFixture) createdMounts(host map[string]any) []pinMount {
	var out []pinMount
	for _, mount := range f.rows[f.old].mounts {
		source := mount.Name
		if mount.Type == "bind" {
			source = mount.Source
		}
		found := false
		binds, _ := host["Binds"].([]any)
		for _, val := range binds {
			s, _ := val.(string)
			src, tail, _ := strings.Cut(s, ":")
			dst, mode, _ := strings.Cut(tail, ":")
			if src == source && dst == mount.Destination && (mode != "ro") == mount.RW {
				found = true
			}
		}
		extra, _ := host["Mounts"].([]any)
		for _, raw := range extra {
			entry, _ := raw.(map[string]any)
			if entry["Source"] == source && entry["Type"] == mount.Type && entry["Target"] == mount.Destination && entry["ReadOnly"] == !mount.RW {
				found = true
			}
		}
		if found {
			out = append(out, mount)
		}
	}
	return out
}

func (f *pinEngineFixture) cgroup(v *pinMockContainer) {
	base := "/docker/" + v.id
	f.put(fmt.Sprintf("/proc/%d/cgroup", v.pid), "0::"+base+"\n")
	cpus := v.host["CpusetCpus"].(string)
	f.put("/sys/fs/cgroup"+base+"/cpuset.cpus", cpus+"\n")
	effective := cpus
	if cpus == "" {
		effective = "0-3"
		if f.badCgroup {
			effective = "0-2"
		}
	}
	f.put("/sys/fs/cgroup"+base+"/cpuset.cpus.effective", effective+"\n")
}
func (f *pinEngineFixture) record(op string, v *pinMockContainer) {
	f.events = append(f.events, op+":"+v.id)
	if f.onAction != nil {
		f.onAction(op, v)
	}
}
func (f *pinEngineFixture) ctx(t *testing.T) context.Context {
	return WithGrant(t.Context(), hwPin, []string{f.old, "template:media"})
}
func (f *pinEngineFixture) prepare(t *testing.T) powerOperation {
	t.Helper()
	op, err := f.h.prepareDockerPinRecreation(f.ctx(t), f.d, f.old, "media")
	if err != nil {
		t.Fatal("pin preflight failed", err)
	}
	return op
}
func TestNativePinRecreation(t *testing.T) {
	f := newPinEngineFixture(t)
	op := f.prepare(t)
	if _, err := op.apply(WithGrant(t.Context(), hwPin, []string{f.old})); !errors.Is(err, ErrNotApplied) || len(f.events) != 0 {
		t.Fatal("missing template grant accepted", err)
	}
	out, err := op.apply(f.ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if out["new_id"] != f.fresh || out["old_id"] != f.old || out["effective_cpus"] != "0-3" || out["inherited"] != true || out["saved"] != "" || out["live"] != "" || out["template_managed"] != true {
		t.Fatal("incorrect inheritance evidence", out)
	}
	for _, k := range []string{"mounts_digest", "siblings_digest", "template_digest"} {
		if s, ok := out[k].(string); !ok || len(s) != 64 {
			t.Fatal("missing digest", k)
		}
	}
	if f.rows[f.old] != nil || f.rows[f.fresh].name != "media" || f.rows[f.fresh].status != "running" || f.rows[f.other].name != "neighbor" {
		t.Fatal("bad replacement state")
	}
	expected := []string{"create:" + f.fresh, "stop:" + f.old, "rename:" + f.old, "rename:" + f.fresh, "start:" + f.fresh, "remove:" + f.old}
	if !slices.Equal(f.events, expected) {
		t.Fatal("unsafe staging order", f.events)
	}
	updated := f.get(pinTemplateDir + "/user-media.xml")
	if updated != strings.Replace(f.xml, ">1</CPUset>", "></CPUset>", 1) {
		t.Fatal("unrelated template bytes changed")
	}
}
func TestNativePinRecreationOOMReadback(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("disabled-%t", disabled), func(t *testing.T) {
			f := newPinEngineFixture(t)
			f.rows[f.old].host["OomKillDisable"] = nil
			f.onAction = func(action string, v *pinMockContainer) {
				if action == "start" && v.id == f.fresh {
					v.host["OomKillDisable"] = disabled
				}
			}
			_, err := f.prepare(t).apply(f.ctx(t))
			if !disabled && (err != nil || f.rows[f.old] != nil) {
				t.Fatal("native OOM default blocked replacement", err)
			}
			if disabled && (err == nil || f.rows[f.old] == nil || f.rows[f.old].status != "running" || f.rows[f.fresh] != nil) {
				t.Fatal("unexpected OOM behavior did not restore the original container")
			}
		})
	}
}
func TestNativePinRecreationRollback(t *testing.T) {
	for _, name := range []string{"wrong cgroup", "cannot start", "dirty at stop", "canceled at switch", "canceled during create", "sibling changed", "template drift", "lost mount", "old removal fails", "dirty replacement"} {
		t.Run(name, func(t *testing.T) {
			f := newPinEngineFixture(t)
			ctx, cancel := context.WithCancel(f.ctx(t))
			defer cancel()
			switch name {
			case "wrong cgroup":
				f.badCgroup = true
			case "cannot start":
				f.failStart = true
			case "dirty at stop":
				f.dirtyStop = true
			case "canceled during create":
				f.onAction = func(op string, v *pinMockContainer) {
					if op == "create" {
						cancel()
					}
				}
			case "canceled at switch":
				f.onAction = func(op string, v *pinMockContainer) {
					if op == "rename" && v.id == f.fresh {
						cancel()
					}
				}
			case "sibling changed":
				f.onAction = func(op string, v *pinMockContainer) {
					if op == "create" {
						f.rows[f.other].config["Hostname"] = "independently-changed"
					}
				}
			case "lost mount":
				f.onAction = func(op string, v *pinMockContainer) {
					if op == "start" && v.id == f.fresh {
						v.mounts[0].RW = !v.mounts[0].RW
					}
				}
			case "old removal fails":
				f.failOldRemove = true
			case "template drift":
				f.onAction = func(op string, v *pinMockContainer) {
					if op == "start" && v.id == f.fresh {
						f.put(pinTemplateDir+"/user-media.xml", strings.Replace(f.xml, ">keep<", ">changed elsewhere<", 1))
					}
				}
			case "dirty replacement":
				f.onAction = func(op string, v *pinMockContainer) {
					if op == "start" && v.id == f.fresh {
						f.rows[f.fresh].changed = true
						f.rows[f.other].config["Hostname"] = "changed"
					}
				}
			}
			op := f.prepare(t)
			_, err := op.apply(ctx)
			if err == nil || f.rows[f.old] == nil || f.rows[f.old].name != "media" || f.rows[f.old].status != "running" || slices.Contains(f.events, "remove:"+f.old) {
				t.Fatalf("original not preserved: %v %q", err, f.events)
			}
			if name != "dirty replacement" && f.rows[f.fresh] != nil {
				t.Fatal("staged container leak")
			}
			if name == "dirty replacement" && (f.rows[f.fresh] == nil || f.rows[f.fresh].name == "media") {
				t.Fatal("dirty replacement not retained for recovery")
			}
			want := f.xml
			if name == "template drift" {
				want = strings.Replace(f.xml, ">keep<", ">changed elsewhere<", 1)
			}
			if f.get(pinTemplateDir+"/user-media.xml") != want {
				t.Fatal("template recovery lost bytes")
			}
			if name == "sibling changed" && slices.Contains(f.events, "stop:"+f.old) {
				t.Fatal("stale sibling generation disturbed original")
			}
		})
	}
}
func TestNativePinRecreationPreconditions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*pinEngineFixture)
	}{
		{"dirty", func(f *pinEngineFixture) { f.rows[f.old].changed = true }},
		{"paused", func(f *pinEngineFixture) { f.rows[f.old].status = "paused" }},
		{"anonymous port", func(f *pinEngineFixture) { f.rows[f.old].host["PublishAllPorts"] = true }},
		{"tmpfs", func(f *pinEngineFixture) {
			f.rows[f.old].mounts = append(f.rows[f.old].mounts, pinMount{Type: "tmpfs", Destination: "/ephemeral"})
		}},
		{"dependent network", func(f *pinEngineFixture) { f.rows[f.other].host["NetworkMode"] = "container:" + f.old }},
		{"ambiguous template", func(f *pinEngineFixture) { f.put(pinTemplateDir+"/other.xml", f.xml) }},
		{"template CPU override", func(f *pinEngineFixture) {
			f.put(pinTemplateDir+"/user-media.xml", strings.Replace(f.xml, "</Container>", "<ExtraParams>--cpuset-cpus=1</ExtraParams></Container>", 1))
		}},
		{"wrong cgroup PID", func(f *pinEngineFixture) { f.put("/proc/501/cgroup", "0::/docker/"+f.other) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPinEngineFixture(t)
			tc.alter(f)
			_, err := f.h.prepareDockerPinRecreation(f.ctx(t), f.d, f.old, "media")
			if err == nil || len(f.events) != 0 {
				t.Fatal("ineligible re-creation reached engine mutation")
			}
		})
	}
}

func TestNativePinRecreationLostRemoveAcknowledgement(t *testing.T) {
	f := newPinEngineFixture(t)
	f.loseOldRemoveAck = true
	out, err := f.prepare(t).apply(f.ctx(t))
	if err != nil || out["new_id"] != f.fresh || f.rows[f.old] != nil || f.rows[f.fresh].status != "running" {
		t.Fatal("lost DELETE acknowledgement was not resolved using both immutable IDs", out, err)
	}
}

func TestNativePinRecreationRejectsApprovedStateDrift(t *testing.T) {
	for _, field := range []string{"mount", "template", "sibling"} {
		t.Run(field, func(t *testing.T) {
			f := newPinEngineFixture(t)
			op := f.prepare(t)
			switch field {
			case "mount":
				f.rows[f.old].mounts[0].Source = "/srv/replaced"
			case "template":
				f.put(pinTemplateDir+"/user-media.xml", strings.Replace(f.xml, ">keep<", ">new<", 1))
			case "sibling":
				f.rows[f.other].host["CpusetCpus"] = "0-1"
			}
			if _, err := op.apply(f.ctx(t)); !errors.Is(err, ErrNotApplied) || len(f.events) != 0 {
				t.Fatal("stale approval mutated a container", field, err)
			}
		})
	}
}

func TestNativePinRecreationReusesAnonymousVolume(t *testing.T) {
	f := newPinEngineFixture(t)
	vol := strings.Repeat("8", 64)
	f.rows[f.old].mounts = append(f.rows[f.old].mounts, pinMount{Type: "volume", Driver: "local", Name: vol, Source: "/var/lib/docker/volumes/" + vol + "/_data", Destination: "/cache", RW: true})
	out, err := f.prepare(t).apply(f.ctx(t))
	if err != nil || out["inherited"] != true || len(f.rows[f.fresh].mounts) != 3 {
		t.Fatal("anonymous volume did not reach the replacement", err)
	}
	var forwarded []struct{ Type, Source, Target string }
	encoded, _ := json.Marshal(f.rows[f.fresh].host["Mounts"])
	if json.Unmarshal(encoded, &forwarded) != nil || len(forwarded) != 1 || forwarded[0].Source != vol || forwarded[0].Target != "/cache" {
		t.Fatal("anonymous source was not pinned by name")
	}
}
