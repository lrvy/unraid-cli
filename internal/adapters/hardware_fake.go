package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
)

func (f FakeHardware) HardwareVersion(ctx context.Context, action, key string, args map[string]any) (string, error) {
	defer f.locked("hardwareVersion")()
	if action == hwPin && args["recreate"] == true {
		keys, err := pinRecreationTargets(args)
		if err != nil || len(keys) != 2 || (key != keys[0] && key != keys[1]) {
			return "", errTarget
		}
		version := f.fakeReplacementGeneration(keys)
		if version == "" {
			return "", errTarget
		}
		return version, nil
	}

	if boot := f.Versions["host"]; boot != "" && f.Versions[key] != "" {
		return hash(boot + "|" + f.Versions[key] + "|" + f.Tasks[action+":"+key]), nil
	}
	return "", errTarget
}

func (f FakeHardware) HardwareReport(ctx context.Context, action string) (HardwareReport, error) {
	defer f.locked(action)()
	var data HardwareReport
	if raw := f.Tasks[action]; raw != "" {
		err := json.Unmarshal([]byte(raw), &data)
		return data, err
	}
	return HardwareReport{Reason: "no simulated hardware observation"}, nil
}

func (f FakeHardware) ChangeHardware(ctx context.Context, action, key string, args map[string]any) (map[string]any, error) {
	if err := authorize(ctx, action, key); err != nil {
		return nil, err
	}
	defer f.locked(action)()
	if f.Fail[key] || f.Versions[key] == "" {
		return nil, ErrNotApplied
	}
	input, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	f.Tasks[action+":"+key] = string(input)
	var saved map[string]any
	if err := json.Unmarshal([]byte(f.Tasks[action+":"+key]), &saved); err != nil {
		return nil, err
	}
	switch action {
	case hwButton:
		return map[string]any{"saved": saved["behavior"]}, nil
	case hwGovernor:
		return map[string]any{"saved": saved["governor"], "live": map[string]any{"cpu0": saved["governor"]}}, nil
	case hwIsolation:
		return map[string]any{"requested": saved["cpus"], "saved": []any{saved["cpus"]}, "live": "", "boot_id": f.Versions["host"], "reboot_required": true}, nil
	case hwPin:
		return map[string]any{"target": key, "saved": saved["cpus"], "live": saved["cpus"]}, nil
	case hwUPSConfig:
		service, ok := saved["service"].(string)
		if !ok {
			service = "disable"
		}
		return map[string]any{"saved_digest": hash(string(input)), "service": service, "running": service == "enable"}, nil
	case pciVFIOAction:
		return map[string]any{"address": saved["target"], "vendor_device": "1234:5678", "enabled": saved["enabled"], "saved": saved["enabled"], "live_driver": "fixture", "boot_id": f.Versions["host"], "reboot_required": true}, nil
	case pciSRIOVAction:
		if count, ok := saved["count"].(float64); ok {
			vfs := []map[string]any{}
			for i := 0; i < int(count); i++ {
				vfs = append(vfs, map[string]any{"address": fmt.Sprintf("0001:%02x:%02x.%x", i>>8, (i>>3)&31, i&7), "index": i})
			}
			return map[string]any{"address": saved["target"], "vendor_device": "1234:5678", "saved_count": count, "live_count": count, "virtual_functions": vfs}, nil
		}
		driver := "fixture"
		if saved["vfio"] == true {
			driver = "vfio-pci"
		}
		mac, _ := saved["mac"].(string)
		return map[string]any{"vf": saved["target"], "pf": "0001:02:00.0", "index": "0", "driver": driver, "mac": mac, "saved_digest": hash(string(input))}, nil
	case "hardware.drivers.rebuild":
		return map[string]any{"module_count": 1, "index_digest": hash("fixture driver index")}, nil
	}
	return nil, errTarget
}
func (f FakeHardware) VerifyHardwareBoot(ctx context.Context, action, key string, prior map[string]any) (map[string]any, bool, error) {
	defer f.locked("hardwareBootReadback")()
	boot := f.Versions["host"]
	if boot == "" || boot == prior["boot_id"] || f.Fail[key] {
		return nil, false, nil
	}
	var saved map[string]any
	if json.Unmarshal([]byte(f.Tasks[action+":"+key]), &saved) != nil {
		return nil, false, nil
	}
	var live any
	if json.Unmarshal([]byte(f.Tasks["live:"+action+":"+key]), &live) != nil {
		return nil, false, nil
	}
	after := maps.Clone(prior)
	switch action {
	case hwIsolation:
		val, ok := live.(string)
		if !ok || val != prior["requested"] || val != saved["cpus"] {
			return nil, false, nil
		}
		after["live"] = val
	case pciVFIOAction:
		val, ok := live.(bool)
		if !ok || val != prior["enabled"] || val != saved["enabled"] || prior["address"] != strings.TrimPrefix(key, "pci:") {
			return nil, false, nil
		}
		after["live_driver"] = "fixture"
		if val {
			after["live_driver"] = "vfio-pci"
		}
	default:
		return nil, false, nil
	}
	after["boot_id"] = boot
	after["reboot_required"] = false
	return after, true, nil
}

func (f FakeHardware) ChangeVFIOGroup(ctx context.Context, args map[string]any) (map[string]map[string]any, error) {
	_, keys, _, err := requestedVFIOGroup(args)
	if err != nil {
		return nil, ErrNotApplied
	}
	if err := authorize(ctx, pciVFIOAction, keys...); err != nil {
		return nil, ErrNotApplied
	}
	defer f.locked(pciVFIOAction)()
	for _, k := range keys {
		if f.Versions[k] == "" || f.Fail[k] {
			return nil, ErrNotApplied
		}
	}
	results := map[string]map[string]any{}
	for _, k := range keys {
		saved := maps.Clone(args)
		saved["target"] = strings.TrimPrefix(k, "pci:")
		raw, err := json.Marshal(saved)
		if err != nil {
			return nil, err
		}
		f.Tasks[pciVFIOAction+":"+k] = string(raw)
		results[k] = map[string]any{"address": saved["target"], "vendor_device": "1234:5678", "enabled": saved["enabled"], "saved": saved["enabled"], "live_driver": "fixture", "boot_id": f.Versions["host"], "reboot_required": true}
	}
	return results, nil
}
