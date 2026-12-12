package adapters

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

type diskPower struct {
	Slot, Device, ID, Status string
	Standby                  bool
}

var unassignedSpinSlot = regexp.MustCompile(`^dev[0-9]+$`)

// Resolve a serial to the exact native slot. A group selector could affect
// siblings, and a boot device must never be selected as an array disk.
func (n NativeStorage) diskPowerState(id string) (diskPower, error) {
	array, err := n.arrayStatus()
	if err != nil {
		return diskPower{}, err
	}
	if array["fsState"] != "Started" || array["mdState"] != "STARTED" {
		return diskPower{}, errTarget
	}
	rows, err := n.smartRecords()
	if err != nil {
		return diskPower{}, err
	}
	row, err := matchDevice(rows, id)
	if err != nil {
		return diskPower{}, err
	}
	if row["spundown"] != "1" && row["spundown"] != "0" {
		return diskPower{}, errTarget
	}
	var found diskPower
	for key, r := range rows {
		if r["id"] != id || r["device"] != row["device"] {
			continue
		}
		slot, unassigned := strings.CutPrefix(key, "unassigned:")
		if !safe(slot) || r["name"] != "" && r["name"] != slot || (slotRecord{Name: slot, Type: r["type"], Boot: r["bootPool"]}).protected() {
			return diskPower{}, errTarget
		}
		status := r["status"]
		if unassigned {
			// device_list renders devs.ini rows with their native devN selector.
			if !unassignedSpinSlot.MatchString(slot) || r["name"] != slot || r["type"] != "" || status != "" {
				return diskPower{}, errTarget
			}
			status = "unassigned"
		} else if status != "DISK_OK" || r["type"] != "Data" && r["type"] != "Parity" && r["type"] != "Cache" {
			return diskPower{}, errTarget
		}
		found = diskPower{Slot: slot, Device: r["device"], ID: id, Status: status, Standby: r["spundown"] == "1"}
		// Both emhttp indexes share the command selector namespace. Reject
		// an alias, a saved assignment, or a selector collision across them.
		for otherKey, other := range rows {
			otherSlot, _ := strings.CutPrefix(otherKey, "unassigned:")
			if otherKey != key && (otherSlot == slot || other["device"] == found.Device || other["id"] == id || other["idSb"] == id) {
				return diskPower{}, errTarget
			}
		}
		return found, nil
	}
	return diskPower{}, errTarget
}

func (n NativeStorage) SpinVersion(ctx context.Context, key string) (string, error) {
	id, ok := strings.CutPrefix(key, "disk:")
	if !ok {
		return "", errTarget
	}
	p, err := n.diskPowerState(id)
	if err != nil {
		return "", err
	}
	return storageDigest(p), nil
}

func (n NativeStorage) Spin(ctx context.Context, id string, down bool) (Reference, error) {
	cmd := "spinup"
	if down {
		cmd = "spindown"
	}
	if err := authorize(ctx, "storage.disk."+cmd, "disk:"+id); err != nil {
		return Reference{}, err
	}
	before, err := n.diskPowerState(id)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if before.Standby == down {
		return Reference{Ref: storageDigest(before)}, nil
	}
	native := "cmdSpinup"
	if down {
		native = "cmdSpindown"
	}
	if _, err := n.tool.run(ctx, emcmd, url.Values{native: {before.Slot}}.Encode()); err != nil {
		return Reference{}, err
	}
	want := before
	want.Standby = down
	return waitStorage(ctx, func(_ context.Context) (Reference, bool) {
		now, err := n.diskPowerState(id)
		return Reference{Ref: storageDigest(now)}, err == nil && now == want
	})
}

func (f FakeStorage) SpinVersion(ctx context.Context, key string) (string, error) {
	return f.Version(ctx, key)
}
func (f FakeStorage) Spin(ctx context.Context, id string, down bool) (Reference, error) {
	defer f.locked("spin")()
	action := "storage.disk.spinup"
	if down {
		action = "storage.disk.spindown"
	}
	if err := authorize(ctx, action, "disk:"+id); err != nil {
		return Reference{}, err
	}
	return f.change("disk:"+id, func() { f.DiskStandby[id] = down })
}
