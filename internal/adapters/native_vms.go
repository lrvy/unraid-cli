package adapters

import (
	"context"
	"strings"
)

type NativeVMs struct{ tool nativeTool }

const virsh = "/usr/bin/virsh"

func (n NativeVMs) Domains(ctx context.Context, id string) (List[string], error) {
	s, e := n.tool.run(ctx, virsh, "list", "--all", "--uuid")
	if e != nil {
		return List[string]{}, e
	}
	return namesIn(s, id)
}
func (n NativeVMs) Version(ctx context.Context, key string) (string, error) {
	id, ok := strings.CutPrefix(key, "vm:")
	if !ok || !safe(id) {
		return "", errTarget
	}
	actual, e := n.tool.run(ctx, virsh, "domuuid", id)
	if e != nil || actual != id {
		return "", errTarget
	}
	xml, e := n.tool.run(ctx, virsh, "dumpxml", id)
	if e != nil {
		return "", e
	}
	state, e := n.tool.run(ctx, virsh, "domstate", id)
	return hash(xml + state), e
}
func (n NativeVMs) Lifecycle(ctx context.Context, id string, start bool) (Reference, error) {
	if e := authorize(ctx, verb("vm.lifecycle", start), "vm:"+id); e != nil {
		return Reference{}, e
	}
	if _, e := n.Version(ctx, "vm:"+id); e != nil {
		return Reference{}, e
	}
	op, want := "shutdown", "shut off"
	if start {
		op, want = "start", "running"
	}
	if _, e := n.tool.run(ctx, virsh, op, id); e != nil {
		return Reference{}, e
	}
	s, e := n.tool.run(ctx, virsh, "domstate", id)
	if e != nil || s != want {
		return Reference{}, errTarget
	}
	return Reference{Ref: id + ":" + s}, nil
}
func (n NativeVMs) Snapshot(ctx context.Context, id, name string) (Reference, error) {
	if e := authorize(ctx, "vm.snapshot.create", "vm:"+id); e != nil {
		return Reference{}, e
	}
	if _, e := n.Version(ctx, "vm:"+id); e != nil || !safe(name) {
		return Reference{}, errTarget
	}
	if _, e := n.tool.run(ctx, virsh, "snapshot-create-as", id, name); e != nil {
		return Reference{}, e
	}
	s, e := n.tool.run(ctx, virsh, "snapshot-list", id, "--name")
	for _, v := range strings.Split(s, "\n") {
		if e == nil && v == name {
			return Reference{Ref: v}, nil
		}
	}
	return Reference{}, errTarget
}
