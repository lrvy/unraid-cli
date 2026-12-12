package adapters

import (
	"context"
	"maps"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

func (f FakeVMs) Configuration(ctx context.Context, id string) (Fields, error) {
	defer f.locked("vmConfiguration")()
	if _, ok := f.VMStates[id]; !ok {
		return Fields{}, errTarget
	}
	v := maps.Clone(f.VMConfigs["vm:"+id])
	if v == nil {
		v = map[string]string{}
	}
	v["uuid"] = id
	v["state"] = f.VMStates[id]
	return Fields{Values: v}, nil
}
func (f FakeVMs) DiskConfiguration(ctx context.Context, id string) (Fields, error) {
	defer f.locked("vmDisks")()
	if _, ok := f.VMStates[id]; !ok {
		return Fields{}, errTarget
	}
	v := map[string]string{"uuid": id}
	for k, d := range f.VMConfigs {
		if strings.HasPrefix(k, "vm-disk:"+id+"/") {
			drive := strings.TrimPrefix(k, "vm-disk:"+id+"/")
			v[drive+".format"] = d["format"]
			v[drive+".capacity_bytes"] = d["capacity_bytes"]
		}
	}
	return Fields{Values: v}, nil
}

func (f FakeVMs) Log(ctx context.Context, id string, tail int) (Fields, error) {
	defer f.locked("vmLog")()
	if _, ok := f.VMStates[id]; !ok || tail <= 0 {
		return Fields{}, errTarget
	}
	return Fields{Values: map[string]string{"uuid": id, "text": strings.Join(f.VMLogs[id][max(0, len(f.VMLogs[id])-tail):], "\n")}}, nil
}
func (f FakeVMs) ManageVersion(ctx context.Context, action, key string, in map[string]any) (string, error) {
	defer f.locked("vmManageVersion")()
	id, _, e := vmRequest(action, in)
	if e != nil {
		return "", e
	}
	switch action {
	case "vm.virtio.download":
		if f.VMConfigs[key] != nil {
			return "", errTarget
		}
		return hash("absent:" + f.Versions[key]), nil
	case "vm.virtio.cancel":
		if f.VMConfigs[key]["transfer_id"] != in["transfer_id"] {
			return "", errTarget
		}
		return hash(f.Versions[key] + f.VMConfigs[key]["transfer_id"]), nil
	case "vm.external_snapshot.create", "vm.external_snapshot.revert", "vm.external_snapshot.remove":
		if strings.HasPrefix(key, "snapshot:") {
			v, exists := f.VMConfigs[key]
			branch, _ := in["branch"].(string)
			creates := action == "vm.external_snapshot.create" || branch != "" && key == catalog.SnapshotKey(id, branch)
			if exists == creates {
				return "", errTarget
			}
			return hash(f.Versions[key] + v["active"]), nil
		}
	case "vm.disk.create", "vm.disk.resize", "vm.disk.detach":
		if strings.HasPrefix(key, "vm-disk:") {
			_, exists := f.VMConfigs[key]
			if exists == (action == "vm.disk.create") {
				return "", errTarget
			}
			return hash(f.Versions[key] + strconv.FormatBool(exists)), nil
		}
	case "vm.template.save", "vm.template.import", "vm.template.delete":
		if strings.HasPrefix(key, "vm-template:") {
			_, exists := f.VMConfigs[key]
			if exists != (action == "vm.template.delete") {
				return "", errTarget
			}
			return hash(f.Versions[key] + strconv.FormatBool(exists)), nil
		}
	case "vm.clone":
		if key == "vm:"+in["new_uuid"].(string) {
			if _, ok := f.VMStates[in["new_uuid"].(string)]; ok {
				return "", errTarget
			}
			return "absent:" + key, nil
		}
	}
	if action == "vm.create" {
		if _, ok := f.VMStates[id]; ok {
			return "", errTarget
		}
		return "absent:" + id, nil
	}
	if strings.HasPrefix(key, "vm-media:") && f.Versions[key] == "" {
		return "", errTarget
	}
	if v := f.Versions[key]; v != "" {
		return hash(v + "\x00" + f.VMStates[id]), nil
	}
	return "", errTarget
}
func (f FakeVMs) Manage(ctx context.Context, action string, in map[string]any, expected ...string) (Reference, error) {
	defer f.locked("vmManage")()
	id, keys, e := vmRequest(action, in)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	if e = authorize(ctx, action, keys...); e != nil {
		return Reference{}, e
	}
	key := "vm:" + id
	v := maps.Clone(f.VMConfigs[key])
	if v == nil {
		v = map[string]string{}
	}

	switch action {
	case "vm.virtio.download", "vm.virtio.cancel", "vm.virtio.remove":
		k := "vm-media:" + id
		switch action {
		case "vm.virtio.download":
			if f.VMConfigs[k] != nil {
				return Reference{}, ErrNotApplied
			}
			v = map[string]string{"status": "downloaded", "sha256": in["sha256"].(string), "transfer_id": in["transfer_id"].(string), "iso": id}
			f.VMConfigs[k] = maps.Clone(v)
		case "vm.virtio.cancel":
			if f.VMConfigs[k]["transfer_id"] != in["transfer_id"] {
				return Reference{}, ErrNotApplied
			}
			delete(f.VMConfigs, k)
			v = map[string]string{"status": "canceled", "transfer_id": in["transfer_id"].(string)}
		case "vm.virtio.remove":
			if f.VMConfigs[k]["sha256"] != in["sha256"] || f.VMConfigs[k]["selected"] == "yes" {
				return Reference{}, ErrNotApplied
			}
			delete(f.VMConfigs, k)
			v = map[string]string{"status": "removed"}
		}
		f.Versions[k] = disk.ID()
		return vmReceipt(id, v), nil
	case "vm.virtio.select":
		k := "vm-media:" + id
		row := f.VMConfigs[k]
		if row == nil || row["sha256"] != in["sha256"] {
			return Reference{}, ErrNotApplied
		}
		row["selected"] = "yes"
		f.Versions[k] = disk.ID()
		f.Versions["host"] = disk.ID()
		return vmReceipt(id, maps.Clone(row)), nil
	case "vm.external_snapshot.create", "vm.external_snapshot.revert", "vm.external_snapshot.remove":
		method, _ := in["method"].(string)
		if method == "" {
			method = "QEMU"
		}
		memory, explicit := in["memory"].(bool)
		branch, _ := in["branch"].(string)
		live := f.VMStates[id] == "running"
		if f.VMStates[id] != "shut off" && !(action == "vm.external_snapshot.create" && live && explicit && method == "QEMU") ||
			method != "QEMU" && (memory || branch != "") || action == "vm.external_snapshot.create" && memory && !live {
			return Reference{}, ErrNotApplied
		}
		name := in["name"].(string)
		k := catalog.SnapshotKey(id, name)
		row, exists := f.VMConfigs[k]
		drives, e := catalog.VMExternalDrives(in)
		if e != nil {
			return Reference{}, ErrNotApplied
		}
		if exists && row["method"] != method {
			return Reference{}, ErrNotApplied
		}
		switch action {
		case "vm.external_snapshot.create":
			if exists {
				return Reference{}, ErrNotApplied
			}
			row = map[string]string{"method": method, "active": "yes", "registered": "true", "memory": strconv.FormatBool(memory), "state": "shutoff"}
			if live {
				row["state"] = "disk-snapshot"
				if memory {
					row["state"] = "running"
				}
			}
			f.VMConfigs[k] = row
		case "vm.external_snapshot.revert":
			if !exists || method == "QEMU" && row["active"] != "yes" && branch == "" ||
				(row["memory"] == "true") != memory || memory && branch == "" || branch != "" && f.VMConfigs[catalog.SnapshotKey(id, branch)] != nil {
				return Reference{}, ErrNotApplied
			}
			var newer []string
			if entries, ok := in["newer"].([]any); ok {
				for _, x := range entries {
					key := catalog.SnapshotKey(id, x.(string))
					if f.VMConfigs[key]["active"] != "yes" {
						return Reference{}, ErrNotApplied
					}
					newer = append(newer, key)
				}
			}
			for _, key := range newer {
				f.VMConfigs[key]["active"] = "no"
				f.Versions[key] = disk.ID()
			}
			switch method {
			case "QEMU":
				row["active"] = "no"
				if branch != "" {
					branchKey := catalog.SnapshotKey(id, branch)
					f.VMConfigs[branchKey] = map[string]string{"method": method, "active": "yes", "registered": "true", "state": "shutoff"}
					f.Versions[branchKey] = disk.ID()
					if memory {
						f.VMStates[id] = "running"
						f.Versions[key] = disk.ID()
					}
				}
			case "ZFS":
				delete(f.VMConfigs, k)
				row["registered"] = "false"
			}
		case "vm.external_snapshot.remove":
			if !exists || method == "QEMU" && row["active"] != "no" {
				return Reference{}, ErrNotApplied
			}
			delete(f.VMConfigs, k)
			row["registered"] = "false"
		}
		row["overlay_retained"] = "yes"
		if in["delete_images"] == true {
			row["overlay_retained"] = "no"
			row["deleted_images"] = strconv.Itoa(len(drives))
		}
		f.Versions[k] = disk.ID()
		return vmReceipt(name, maps.Clone(row)), nil

	case "vm.disk.create", "vm.disk.resize", "vm.disk.detach":
		if f.VMStates[id] != "shut off" {
			return Reference{}, ErrNotApplied
		}
		drive := in["drive"].(string)
		k := "vm-disk:" + id + "/" + drive
		values := maps.Clone(f.VMConfigs[k])
		if values == nil {
			values = map[string]string{}
		}
		if a, ok := in["format"].(string); ok {
			values["format"] = a
		}
		if s, ok := in["size_mib"].(float64); ok {
			values["capacity_bytes"] = strconv.FormatInt(int64(s)<<20, 10)
		}
		values["attached"] = strconv.FormatBool(action != "vm.disk.detach")
		if action == "vm.disk.detach" {
			delete(f.VMConfigs, k)
		} else {
			f.VMConfigs[k] = maps.Clone(values)
		}
		f.Versions[k] = disk.ID()
		f.Versions[key] = disk.ID()
		return vmReceipt(id, values), nil
	case "vm.settings.update":
		for k, val := range in {
			if k != "target" {
				if s, ok := val.(string); ok {
					v[vmSettings[k]] = s
				}
			}
		}
		v["observed_service"] = "stopped"
		if v["SERVICE"] == "enable" {
			v["observed_service"] = "running"
		}
		f.VMConfigs["vm-settings"] = maps.Clone(v)
		f.Versions["host"] = disk.ID()
		return vmReceipt("host", v), nil
	case "vm.template.import", "vm.template.save", "vm.template.delete":
		name := id
		if action == "vm.template.save" {
			name = in["name"].(string)
		}
		k := "vm-template:" + name
		if action == "vm.template.delete" {
			delete(f.VMConfigs, k)
			v["registry"] = "absent"
		} else {
			v["template"] = name
			f.VMConfigs[k] = maps.Clone(v)
		}
		f.Versions[k] = disk.ID()
		return vmReceipt(name, v), nil
	case "vm.console.open":
		if f.VMStates[id] != "running" {
			return Reference{}, ErrNotApplied
		}
		v["protocol"] = "vnc"
		v["authentication"] = "webui_session"
	case "vm.usb.hotplug":
		v["port"] = in["port"].(string)
		v["live_attached"] = strconv.FormatBool(in["attach"].(bool))
	case "vm.clone":
		dst := in["new_uuid"].(string)
		if _, ok := f.VMStates[dst]; ok {
			return Reference{}, ErrNotApplied
		}
		f.VMStates[dst] = "shut off"
		v["source_uuid"] = id
		f.VMConfigs["vm:"+dst] = maps.Clone(v)
		f.Versions["vm:"+dst] = disk.ID()
		return vmReceipt(dst, v), nil
	case "vm.create", "vm.update":
		if action == "vm.create" {
			if _, ok := f.VMStates[id]; ok {
				return Reference{}, ErrNotApplied
			}
			v["name"] = in["name"].(string)
			v["saved_hypervisor"] = "kvm"
			if h, ok := in["hypervisor"].(string); ok {
				v["saved_hypervisor"] = h
			}
			if in["graphics"] == "vnc" || in["graphics"] == "spice" {
				v["saved_graphics"] = in["graphics"].(string)
			}
			if in["cdrom"] == true {
				v["saved_cdrom_sda"] = "present"
			}
			f.VMStates[id] = "shut off"
		}
		if f.VMStates[id] != "shut off" {
			return Reference{}, ErrNotApplied
		}
		v["saved_memory_kib"] = strconv.FormatInt(int64(in["memory_mib"].(float64))*1024, 10)
		v["saved_vcpus"] = strconv.Itoa(int(in["vcpus"].(float64)))
	case "vm.delete":
		if f.VMStates[id] != "shut off" {
			return Reference{}, ErrNotApplied
		}
		delete(f.VMStates, id)
		delete(f.VMConfigs, key)
		delete(f.Versions, key)
		return vmReceipt(id, map[string]string{"definition": "absent"}), nil
	case "vm.lifecycle.managed_save":
		if f.VMStates[id] != "running" || v["managed_save"] == "yes" {
			return Reference{}, ErrNotApplied
		}
		f.VMStates[id], v["managed_save"] = "shut off", "yes"
	case "vm.lifecycle.managed_restore":
		if f.VMStates[id] != "shut off" || v["managed_save"] != "yes" {
			return Reference{}, ErrNotApplied
		}
		f.VMStates[id], v["managed_save"] = "running", "no"
	case "vm.lifecycle.wakeup":
		if f.VMStates[id] != "pmsuspended" {
			return Reference{}, ErrNotApplied
		}
		f.VMStates[id] = "running"
	case "vm.lifecycle.reset", "vm.lifecycle.restart", "vm.lifecycle.hibernate":
		if f.VMStates[id] != "running" {
			return Reference{}, ErrNotApplied
		}
		if action != "vm.lifecycle.hibernate" {
			v["event"] = "reboot"
		} else {
			f.VMStates[id] = "shut off"
			v["suspend_target"] = "disk"
		}
	case "vm.boot_order.update":
		var order []string
		for _, v := range in["order"].([]any) {
			order = append(order, v.(string))
		}
		v["saved_boot_order"] = strings.Join(order, ",")
	case "vm.cdrom.change":
		iso, ok := in["iso"].(string)
		if !ok {
			iso = "ejected"
		}
		v["saved_media"] = iso
		if f.VMStates[id] != "shut off" {
			v["live_media"] = iso
		}
	default:
		return Reference{}, ErrNotApplied
	}
	v["state"] = f.VMStates[id]
	f.VMConfigs[key] = maps.Clone(v)
	f.Versions[key] = disk.ID()
	return vmReceipt(id, v), nil
}

func (f FakeVMs) ExternalSnapshots(ctx context.Context, id string) (Fields, error) {
	defer f.locked("vmExternalSnapshots")()
	if _, ok := f.VMStates[id]; !ok {
		return Fields{}, errTarget
	}
	v := map[string]string{"uuid": id}
	count := 0
	for key, row := range f.VMConfigs {
		if strings.HasPrefix(key, "snapshot:"+id+"/") && row["method"] != "" {
			count++
			name := strings.TrimPrefix(key, "snapshot:"+id+"/")
			v[name+".method"] = row["method"]
			v[name+".state"] = row["state"]
		}
	}
	v["count"] = strconv.Itoa(count)
	return Fields{Values: v}, nil
}
func (f FakeVMs) VirtIOInfo(ctx context.Context, name string) (Fields, error) {
	defer f.locked("vmVirtIOInfo")()
	v := maps.Clone(f.VMConfigs["vm-media:"+name])
	if v == nil {
		return Fields{}, errTarget
	}
	return Fields{Values: v}, nil
}
