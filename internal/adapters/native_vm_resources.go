package adapters

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"strings"
)

// WebGUI's domain_set_memory and domain_set_vcpu redefine the persistent
// domain. Inspect the inactive definition even when the guest is running.
func (n NativeVMs) DefinitionVersion(ctx context.Context, key string) (string, error) {
	id, ok := strings.CutPrefix(key, "vm:")
	if !ok {
		return "", errTarget
	}
	_, raw, err := n.readXML(ctx, id, "--inactive")
	if err != nil {
		return "", err
	}
	return hash(raw), nil
}

func (n NativeVMs) Resize(ctx context.Context, id, action string, value int) (Reference, error) {
	if err := authorize(ctx, action, "vm:"+id); err != nil {
		return Reference{}, err
	}
	before, raw, err := n.readXML(ctx, id, "--inactive")
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	match := func(def managedVMXML) bool {
		switch action {
		case "vm.memory.update":
			return def.Memory.Unit == "KiB" && def.Memory.KiB == int64(value)*1024
		case "vm.vcpu.update":
			return def.CPU.Max == value
		}
		return false
	}
	var args []string
	switch action {
	case "vm.memory.update":
		if value < 1 || value > 1<<30 || before.Memory.Unit != "KiB" || before.Memory.KiB <= 0 {
			return Reference{}, ErrNotApplied
		}
		args = []string{"setmaxmem", id, strconv.Itoa(value) + "MiB", "--config"}
	case "vm.vcpu.update":
		if value < 1 || value > 4096 || before.CPU.Max <= 0 {
			return Reference{}, ErrNotApplied
		}
		args = []string{"setvcpus", id, strconv.Itoa(value), "--maximum", "--config"}
	default:
		return Reference{}, ErrNotApplied
	}
	if !match(before) {
		if _, err = n.tool.run(ctx, virsh, args...); err != nil {
			return Reference{}, err
		}
		before, raw, err = n.readXML(ctx, id, "--inactive")
		if err != nil || !match(before) {
			return Reference{}, errTarget
		}
	}
	fields, err := n.configurationValues(ctx, id, before, raw)
	if err != nil {
		return Reference{}, err
	}
	return Reference{Ref: hash(raw), Values: fields.Values}, nil
}

func (f FakeVMs) DefinitionVersion(ctx context.Context, key string) (string, error) {
	return f.Version(ctx, key)
}
func (f FakeVMs) Resize(ctx context.Context, id, action string, value int) (Reference, error) {
	defer f.locked("resizeVM")()
	if err := authorize(ctx, action, "vm:"+id); err != nil {
		return Reference{}, err
	}
	r, err := f.change("vm:"+id, func() {
		if f.VMResources[id] == nil {
			f.VMResources[id] = map[string]int{}
		}
		f.VMResources[id][action] = value
		key := "vm:" + id
		if f.VMConfigs[key] == nil {
			f.VMConfigs[key] = map[string]string{}
		}
		if action == "vm.vcpu.update" {
			f.VMConfigs[key]["saved_vcpus"] = strconv.Itoa(value)
		} else {
			f.VMConfigs[key]["saved_memory_kib"] = strconv.FormatInt(int64(value)*1024, 10)
		}
	})
	if err != nil {
		return Reference{}, err
	}
	r.Values = maps.Clone(f.VMConfigs["vm:"+id])
	r.Values["state"] = f.VMStates[id]
	return r, nil
}
