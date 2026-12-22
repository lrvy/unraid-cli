package catalog

import (
	"errors"
	"maps"
	"slices"
	"strings"
)

var storagePoolIDs = []string{
	PoolConvert, "storage.pool.btrfs.balance.schedule.update", "storage.pool.btrfs.scrub.schedule.update", "storage.pool.zfs.scrub.schedule.update",
	"storage.pool.maintenance.start", "storage.pool.maintenance.stop", "storage.pool.maintenance.status",
	"storage.disk.btrfs.scrub.start", "storage.disk.btrfs.scrub.cancel", "storage.disk.btrfs.balance.start", "storage.disk.btrfs.balance.cancel",
	"storage.disk.zfs.scrub.start", "storage.disk.zfs.scrub.cancel", "storage.disk.zfs.upgrade",
}

func StoragePoolAction(id string) bool { return slices.Contains(storagePoolIDs, id) }

func storagePoolActions() []Action {
	fields := Schema{Type: "object"}
	evidence := runSchema(Object(map[string]Schema{"ref": Str, "values": fields}, "ref"))
	status := Object(map[string]Schema{"values": fields}, "values")
	var out []Action
	for _, id := range storagePoolIDs {
		p := map[string]Schema{"target": targetSchema("disk"), "pool": targetSchema("pool")}
		a := Action{ID: id, Effect: "exec", Target: "disk", Output: evidence, Preflight: true, Requires: []string{"/var/local/emhttp", "findmnt", "lsblk"}, Evidence: "Read back filesystem identity and correlated maintenance state on the authorized mount"}
		switch {
		case id == PoolConvert:
			a.Target = "pool"
			a.Evidence = "Observed balance conversion and verified allocation profile on the same Btrfs filesystem"
			a.Input = Object(map[string]Schema{"pool": targetSchema("pool"), "profile": pattern("^(single|raid0|raid1|raid1c3|raid1c4|raid10|raid5|raid6)$"), "confirm": Bool}, "pool", "profile", "confirm")
			a.Requires = append(a.Requires, "btrfs")
		case PoolScheduleAction(id):
			a.Target = "pool"
			a.Effect = "write"
			a.Evidence = "Saved pool schedule and native cron entry read back after regeneration"
			a.Input = poolScheduleSchema(id)
			fs, job := "btrfs", "scrub"
			if strings.Contains(id, ".zfs.") {
				fs = "zfs"
			}
			if strings.Contains(id, ".balance.") {
				job = "balance"
			}
			a.Requires = append(a.Requires, "php", "update_cron", "update_"+fs, fs+"_"+job, "/boot/config")
			if fs == "btrfs" {
				a.Requires = append(a.Requires, "btrfs")
			} else {
				a.Requires = append(a.Requires, "zpool")
			}
		case strings.HasPrefix(id, "storage.pool.maintenance."):
			a.Target = "pool"
			p["operation"] = pattern("^(scrub|balance)$")
			onlyPool := maps.Clone(p)
			delete(onlyPool, "target")
			a.Input = Schema{Type: "object", OneOf: []Schema{Object(p, "target"), Object(onlyPool, "pool")}}
			if strings.HasSuffix(id, ".status") {
				a.Preflight = false
				a.Effect = "read"
				a.Output = status
			}
		case id == "storage.disk.zfs.upgrade":
			a.Effect = "write"
			a.Evidence = "Pool GUID and feature state read back after the explicitly confirmed upgrade"
			p["confirm"] = Bool
			a.Input = Object(p, "target", "confirm")
			a.Requires = append(a.Requires, "zpool")
		default:
			a.Input = Object(p, "target")
			tool := "btrfs"
			if strings.Contains(id, ".zfs.") {
				tool = "zpool"
			}
			a.Requires = append(a.Requires, tool)
		}
		out = append(out, a)
	}
	return out
}

func (a Action) poolTargets(in M) ([]string, error) {
	if PoolScheduleAction(a.ID) {
		if err := validatePoolSchedule(in); err != nil {
			return nil, err
		}
	}
	if a.ID == "storage.disk.zfs.upgrade" && in["confirm"] != true {
		return nil, errors.New("pool upgrade requires confirmation")
	}
	// A Btrfs profile conversion rewrites every block group on the pool and
	// cannot be canceled back to the original layout. Require an explicit
	// confirmation flag, same as the ZFS upgrade (P1#12).
	if a.ID == PoolConvert && in["confirm"] != true {
		return nil, errors.New("pool conversion requires confirmation")
	}
	var keys []string
	if id, ok := in["target"].(string); ok {
		keys = append(keys, "disk:"+id)
	}
	if pool, ok := in["pool"].(string); ok {
		keys = append(keys, "pool:"+pool)
	}
	if len(keys) == 0 {
		return nil, errors.New("missing pool or disk")
	}
	return keys, nil
}
