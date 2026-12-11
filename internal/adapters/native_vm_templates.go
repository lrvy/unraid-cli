package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/lrvy/unraid-cli/internal/disk"
	"os"
	"path/filepath"
	"strconv"
)

const vmRegistryPath = "/boot/config/plugins/dynamix.vm.manager/savedtemplates.json"

func (n NativeVMs) templateRegistry() (map[string]json.RawMessage, []byte, error) {
	path := n.vmPath(vmRegistryPath)
	_, e := os.Lstat(path)
	if errors.Is(e, os.ErrNotExist) {
		base := filepath.Dir(path)
		real, e := filepath.EvalSymlinks(base)
		if e != nil || real != base {
			return nil, nil, errTarget
		}
		return map[string]json.RawMessage{}, nil, nil
	}
	if e != nil {
		return nil, nil, e
	}
	data, e := regular(path)
	if e != nil {
		return nil, nil, e
	}
	// PHP writes an empty associative array as [] when its last entry is removed.
	if bytes.Equal(bytes.TrimSpace(data), []byte("[]")) {
		return map[string]json.RawMessage{}, data, nil
	}
	var rows map[string]json.RawMessage
	if e = json.Unmarshal(data, &rows); e != nil || rows == nil {
		return nil, nil, errTarget
	}
	return rows, data, nil
}

func (n NativeVMs) templateGeneration(ctx context.Context, action, id string, in map[string]any) (string, error) {
	rows, data, e := n.templateRegistry()
	if e != nil {
		return "", e
	}
	name := id
	source := ""
	if action == "vm.template.save" {
		name = in["name"].(string)
		d, raw, e := n.readXML(ctx, id, "--inactive")
		if e != nil || d.Memory.KiB%1024 != 0 {
			return "", errTarget
		}
		source = raw
	}
	_, exists := rows[name]
	if exists != (action == "vm.template.delete") {
		return "", errTarget
	}
	return hash(string(data) + "\x00" + source), nil
}

func (n NativeVMs) changeTemplate(ctx context.Context, action, id string, in map[string]any) (Reference, error) {
	rows, original, e := n.templateRegistry()
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	name := id
	values := map[string]string{}
	if action == "vm.template.delete" {
		if _, ok := rows[name]; !ok {
			return Reference{}, ErrNotApplied
		}
		delete(rows, name)
		values["registry"] = "absent"
	} else {
		cpus := 0
		var memory int64
		family := "linux"
		if action == "vm.template.save" {
			d, raw, e := n.readXML(ctx, id, "--inactive")
			if e != nil {
				return Reference{}, ErrNotApplied
			}
			name = in["name"].(string)
			cpus = d.CPU.Max
			memory = d.Memory.KiB
			values["source_digest"] = hash(raw)
		} else {
			t := in["template"].(map[string]any)
			cpus = int(t["vcpus"].(float64))
			memory = int64(t["memory_mib"].(float64)) * 1024
			family = t["os"].(string)
		}
		if _, ok := rows[name]; ok {
			return Reference{}, ErrNotApplied
		}
		profile := map[string]any{"icon": family + ".png", "form": "Custom.form.php", "os": family, "overrides": map[string]any{"domain": map[string]any{"mem": memory, "maxmem": memory, "vcpus": cpus, "vcpu": ""}}}
		rows[name], e = json.Marshal(profile)
		if e != nil {
			return Reference{}, ErrNotApplied
		}
		values["memory_kib"] = strconv.FormatInt(memory, 10)
		values["vcpus"] = strconv.Itoa(cpus)
	}
	_, current, e := n.templateRegistry()
	if e != nil || !bytes.Equal(original, current) {
		return Reference{}, ErrNotApplied
	}
	out, e := json.MarshalIndent(rows, "", "  ")
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	if e = disk.Write(n.vmPath(vmRegistryPath), out); e != nil {
		return Reference{}, e
	}
	_, after, e := n.templateRegistry()
	if e != nil || !bytes.Equal(after, out) {
		return Reference{}, errTarget
	}
	values["template"] = name
	values["registry_digest"] = disk.Hash(after)
	return vmReceipt(name, values), nil
}
