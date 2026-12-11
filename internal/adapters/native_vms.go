package adapters

import (
	"context"
	"encoding/xml"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

type NativeVMs struct {
	tool            nativeTool
	root            string
	driverTransport http.RoundTripper
}

const virsh = "/usr/bin/virsh"

func (n NativeVMs) Domains(ctx context.Context, id string) (List[string], error) {
	valid := catalog.Action{Target: "vm"}
	if id != "" && !valid.ValidScope("vm:"+id) {
		return List[string]{}, errTarget
	}
	s, e := n.tool.run(ctx, virsh, "list", "--all", "--uuid")
	if e != nil {
		return List[string]{}, e
	}
	seen := map[string]bool{}
	for uuid := range strings.FieldsSeq(s) {
		if !valid.ValidScope("vm:"+uuid) || seen[uuid] {
			return List[string]{}, errTarget
		}
		seen[uuid] = true
	}
	return namesIn(s, id)
}

func (n NativeVMs) verifyDomain(ctx context.Context, id string) error {
	if !(catalog.Action{Target: "vm"}).ValidScope("vm:" + id) {
		return errTarget
	}
	// virsh domuuid accepts a domain name or numeric ID. dominfo accepts the
	// stable UUID that the gateway authorizes.
	info, e := n.tool.run(ctx, virsh, "dominfo", id)
	if e != nil {
		return e
	}
	for line := range strings.SplitSeq(info, "\n") {
		label, value, ok := strings.Cut(line, ":")
		if ok && strings.TrimSpace(label) == "UUID" && strings.TrimSpace(value) == id {
			return nil
		}
	}
	return errTarget
}

func (n NativeVMs) Version(ctx context.Context, key string) (string, error) {
	id, ok := strings.CutPrefix(key, "vm:")
	if !ok {
		return "", errTarget
	}
	if e := n.verifyDomain(ctx, id); e != nil {
		return "", e
	}
	domain, e := n.tool.run(ctx, virsh, "dumpxml", id)
	var def struct {
		XMLName xml.Name `xml:"domain"`
		UUID    string   `xml:"uuid"`
	}
	if e != nil || xml.Unmarshal([]byte(domain), &def) != nil || def.UUID != id {
		return "", errTarget
	}
	state, e := n.tool.run(ctx, virsh, "domstate", id)
	if e != nil || state == "" {
		return "", errTarget
	}
	return hash(domain + state), nil
}

type vmTransition struct{ command, state string }

var vmTransitions = map[string]vmTransition{
	"start":      {"start", "running"},
	"stop":       {"shutdown", "shut off"},
	"pause":      {"suspend", "paused"},
	"resume":     {"resume", "running"},
	"force_stop": {"destroy", "shut off"},
}

func (n NativeVMs) Lifecycle(ctx context.Context, id, operation string) (Reference, error) {
	op, ok := vmTransitions[operation]
	if !ok {
		return Reference{}, ErrNotApplied
	}
	if e := authorize(ctx, "vm.lifecycle."+operation, "vm:"+id); e != nil {
		return Reference{}, e
	}
	if e := n.verifyDomain(ctx, id); e != nil {
		return Reference{}, ErrNotApplied
	}
	if _, e := n.tool.run(ctx, virsh, op.command, id); e != nil {
		return Reference{}, e
	}

	// ACPI shutdown returns as soon as the guest receives the request.
	readCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		state, e := n.tool.run(readCtx, virsh, "domstate", id)
		if e != nil {
			return Reference{}, e
		}
		if state == op.state {
			return Reference{Ref: id + ":" + state}, nil
		}
		if operation != "stop" {
			return Reference{}, errTarget
		}
		select {
		case <-readCtx.Done():
			return Reference{}, readCtx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (n NativeVMs) ListSnapshots(ctx context.Context, id string) (List[string], error) {
	if e := n.verifyDomain(ctx, id); e != nil {
		return List[string]{}, e
	}
	return n.snapshotNames(ctx, id)
}

// Keep whitespace in native names, including names created outside this agent.
func (n NativeVMs) snapshotNames(ctx context.Context, id string) (List[string], error) {
	run := n.tool
	if run == nil {
		run = commandOutput
	}
	s, e := run(ctx, virsh, "snapshot-list", id, "--name")
	if e != nil {
		return List[string]{}, e
	}
	out := List[string]{Items: []string{}}
	for name := range strings.SplitSeq(s, "\n") {
		if name != "" {
			out.Items = append(out.Items, name)
		}
	}
	return out, nil
}

type vmSnapshot struct {
	XMLName xml.Name `xml:"domainsnapshot"`
	Name    string   `xml:"name"`
	Domain  string   `xml:"domain>uuid"`
	State   string   `xml:"state"`
	Created string   `xml:"creationTime"`
}

func parseSnapshot(data, id, name string) (vmSnapshot, error) {
	var s vmSnapshot
	if e := xml.Unmarshal([]byte(data), &s); e != nil || s.Name != name || s.Domain != id || s.Created == "" {
		return vmSnapshot{}, errTarget
	}
	return s, nil
}

func (s vmSnapshot) restoredState() string {
	switch s.State {
	case "running", "paused":
		return s.State
	case "shutoff", "disk-snapshot":
		return "shut off"
	default:
		return ""
	}
}

func (n NativeVMs) snapshotDefinition(ctx context.Context, id, name string) (vmSnapshot, string, error) {
	data, e := n.tool.run(ctx, virsh, "snapshot-dumpxml", id, name)
	if e != nil {
		return vmSnapshot{}, "", e
	}
	snapshot, e := parseSnapshot(data, id, name)
	return snapshot, data, e
}

// The VM's state and the saved snapshot can change independently between plan and apply.
func (n NativeVMs) SnapshotVersion(ctx context.Context, key string) (string, error) {
	id, name, ok := catalog.ParseSnapshotKey(key)
	if !ok {
		return "", errTarget
	}
	vm, e := n.Version(ctx, "vm:"+id)
	if e != nil {
		return "", e
	}
	_, data, e := n.snapshotDefinition(ctx, id, name)
	if e != nil {
		return "", e
	}
	return hash(vm + data), nil
}

func (n NativeVMs) Snapshot(ctx context.Context, id, name string) (Reference, error) {
	if e := authorize(ctx, "vm.snapshot.create", "vm:"+id); e != nil {
		return Reference{}, e
	}
	if _, _, ok := catalog.ParseSnapshotKey(catalog.SnapshotKey(id, name)); !ok {
		return Reference{}, ErrNotApplied
	}
	before, e := n.ListSnapshots(ctx, id)
	if e != nil || slices.Contains(before.Items, name) {
		return Reference{}, ErrNotApplied
	}
	if _, e := n.tool.run(ctx, virsh, "snapshot-create-as", id, name); e != nil {
		return Reference{}, e
	}
	list, e := n.snapshotNames(ctx, id)
	if e != nil || !slices.Contains(list.Items, name) {
		return Reference{}, errTarget
	}
	return Reference{Ref: name}, nil
}

func (n NativeVMs) authorizedSnapshot(ctx context.Context, action, id, name string) (vmSnapshot, error) {
	key := catalog.SnapshotKey(id, name)
	if e := authorize(ctx, action, key); e != nil {
		return vmSnapshot{}, e
	}
	if _, _, ok := catalog.ParseSnapshotKey(key); !ok {
		return vmSnapshot{}, ErrNotApplied
	}
	if e := n.verifyDomain(ctx, id); e != nil {
		return vmSnapshot{}, ErrNotApplied
	}
	snapshot, _, e := n.snapshotDefinition(ctx, id, name)
	if e != nil {
		return vmSnapshot{}, ErrNotApplied
	}
	return snapshot, nil
}

func (n NativeVMs) RevertSnapshot(ctx context.Context, id, name string) (Reference, error) {
	snapshot, e := n.authorizedSnapshot(ctx, "vm.snapshot.revert", id, name)
	if e != nil {
		return Reference{}, e
	}
	want := snapshot.restoredState()
	if want == "" {
		return Reference{}, ErrNotApplied
	}
	if _, e := n.tool.run(ctx, virsh, "snapshot-revert", id, name); e != nil {
		return Reference{}, e
	}
	data, e := n.tool.run(ctx, virsh, "snapshot-current", id)
	if e != nil {
		return Reference{}, e
	}
	current, e := parseSnapshot(data, id, name)
	if e != nil || current.Created != snapshot.Created || current.State != snapshot.State {
		return Reference{}, errTarget
	}
	state, e := n.tool.run(ctx, virsh, "domstate", id)
	if e != nil || state != want {
		return Reference{}, errTarget
	}
	return Reference{Ref: current.Name, VMState: state}, nil
}

func (n NativeVMs) DeleteSnapshot(ctx context.Context, id, name string) (Reference, error) {
	if _, e := n.authorizedSnapshot(ctx, "vm.snapshot.delete", id, name); e != nil {
		return Reference{}, e
	}
	before, e := n.snapshotNames(ctx, id)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	i := slices.Index(before.Items, name)
	if i < 0 {
		return Reference{}, ErrNotApplied
	}
	if _, e := n.tool.run(ctx, virsh, "snapshot-delete", id, name); e != nil {
		return Reference{}, e
	}
	after, e := n.snapshotNames(ctx, id)
	if e != nil {
		return Reference{}, e
	}
	remaining := slices.Delete(before.Items, i, i+1)
	slices.Sort(remaining)
	slices.Sort(after.Items)
	if slices.Contains(after.Items, name) || !slices.Equal(remaining, after.Items) {
		return Reference{}, errTarget
	}
	return Reference{Ref: name}, nil
}
