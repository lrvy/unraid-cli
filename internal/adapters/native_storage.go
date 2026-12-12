package adapters

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

type NativeStorage struct {
	fsCheckOpen              func(int) (shareJobProcess, error)
	flash                    flashSource
	diskAdminRoot            string // Fixture root for disk configuration, SMART and scheduler settings.
	poolLaunch               func(string, string, ...string) error
	moverConfig, moverBinary string
	moverBoot                func() (string, error)
	tool                     nativeTool
	disksINI                 string
	arrayINI                 string
	moverPID                 string
	procRoot                 string
	historyLog               string
}

const (
	mdcmd = "/usr/local/sbin/mdcmd"
	emcmd = "/usr/local/sbin/emcmd"
)

func (n NativeStorage) arrayStatus() (map[string]string, error) {
	path := n.arrayINI
	if path == "" {
		path = "/var/local/emhttp/var.ini"
	}
	data, err := file(path)
	return parseINI(data)[""], err
}

func (n NativeStorage) Array(_ context.Context) (Fields, error) {
	state, err := n.arrayStatus()
	return selected(state, "mdState", "fsState", "mdNumDisks", "mdNumDisabled", "mdNumInvalid", "mdNumMissing", "startMode", "configValid", "shareMoverActive"), err
}
func (n NativeStorage) mdStatus(ctx context.Context) (map[string]string, error) {
	s, e := n.tool.run(ctx, mdcmd, "status")
	if e != nil {
		return nil, e
	}
	return parseINI(s)[""], nil
}
func (n NativeStorage) Parity(ctx context.Context) (Fields, error) {
	status, e := n.mdStatus(ctx)
	return selected(status, "mdState", "mdResync", "mdResyncPos", "mdResyncAction", "mdResyncSize", "mdResyncDt", "mdResyncDb", "mdResyncCorr", "sbSyncErrs"), e
}
func (n NativeStorage) diskRecords() (map[string]map[string]string, error) {
	p := n.disksINI
	if p == "" {
		p = "/var/local/emhttp/disks.ini"
	}
	s, e := file(p)
	return parseINI(s), e
}
func (n NativeStorage) device(id string) (map[string]string, error) {
	rows, e := n.diskRecords()
	if e != nil {
		return nil, e
	}
	return matchDevice(rows, id)
}
func matchDevice(rows map[string]map[string]string, id string) (map[string]string, error) {
	var match map[string]string
	for _, row := range rows {
		if row["id"] == id && safe(id) && safe(row["device"]) {
			if match != nil {
				return nil, errTarget
			}
			match = row
		}
	}
	if match == nil {
		return nil, errTarget
	}
	return match, nil
}
func (n NativeStorage) Version(ctx context.Context, key string) (string, error) {
	if key == "host" {
		v, e := n.mdStatus(ctx)
		if e != nil {
			return "", e
		}
		var config []string
		for k, x := range v {
			if strings.HasPrefix(k, "diskId.") || k == "mdState" || k == "mdResyncAction" {
				config = append(config, k+"="+x)
			}
		}
		slices.Sort(config)
		if len(config) == 0 {
			return "", errTarget
		}
		return hash(strings.Join(config, "\n")), nil
	}
	id, ok := strings.CutPrefix(key, "disk:")
	if !ok {
		return "", errTarget
	}
	row, e := n.device(id)
	return hash(id + "/" + row["device"] + "/" + row["status"]), e
}

// Internal-boot installations publish two logical boot slots for one physical
// disk. Identify the shared physical address without conflating the logical slots.
func sameInternalBoot(boot, flash map[string]string) bool {
	return (boot["bootPool"] == "dedicated" || boot["bootPool"] == "shared") &&
		boot["type"] == "Cache" && flash["type"] == "Boot" &&
		boot["id"] != "" && boot["id"] == flash["id"] &&
		boot["device"] != "" && boot["device"] == flash["device"]
}

func (n NativeStorage) Disks(ctx context.Context, id string) (List[Disk], error) {
	out := List[Disk]{Items: []Disk{}}
	rows, err := n.smartRecords()
	if err != nil {
		return out, err
	}
	if sameInternalBoot(rows["boot"], rows["flash"]) {
		delete(rows, "boot")
	}
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		row := rows[name]
		key := row["id"]
		if key == "" || row["device"] == "" || id != "" && id != key {
			continue
		}
		d, err := matchDevice(rows, key)
		if err != nil {
			if id == "" {
				// A list is an inventory: one disk the matcher cannot place must
				// not hide every other disk.
				continue
			}
			return out, err
		}
		route, err := n.smartArgs(d)
		if err != nil {
			return out, err
		}
		report, err := n.tool.run(ctx, nativeSmartctl, append([]string{"-j", "-n", "standby,0", "-a"}, route...)...)
		var doc smartDocument
		if !smartAllowedExit(err) || json.Unmarshal([]byte(report), &doc) != nil {
			if id == "" {
				continue
			}
			return out, errTarget
		}
		// A custom controller/port may address a different physical disk.
		// Without matching serial evidence only the device's default route is safe.
		direct, err := smartDeviceArgs(d, nil)
		if err != nil || (doc.Serial != "" || !slices.Equal(route, direct)) && !smartSerialMatches(d, doc.Serial) {
			if id == "" {
				continue
			}
			return out, errTarget
		}
		out.Items = append(out.Items, Disk{key, d["device"], json.RawMessage(report)})
	}
	if id != "" && len(out.Items) != 1 {
		return out, errTarget
	}
	return out, nil
}
