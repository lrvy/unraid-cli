package adapters

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

type slotRecord struct{ Name, Type, ID, SavedID, Device, Index, Status, FSStatus, FSType, Boot, PoolUUID, FSUUID string }

func (s slotRecord) protected() bool {
	return s.Type == "Boot" || s.Type == "Flash" || s.Name == "flash" || s.Boot != "" && s.Boot != "no"
}
func (s slotRecord) array() bool { return s.Type == "Data" || s.Type == "Parity" }

// blocked reports whether a configured slot points at a disk that cannot be
// brought online. Empty slots that emhttp marks DISK_NP or DISK_NP_DSBL carry
// no disk and start like unused slots.
func (t topologyState) blocked() bool {
	for _, s := range t.slots {
		if (s.ID != "" || s.SavedID != "") && s.Status != "DISK_OK" {
			return true
		}
	}
	return false
}

// canonicalArraySlot returns the record for an array slot that emhttpd has not
// listed yet, using the fixed Unraid slot numbering.
func canonicalArraySlot(name string) (slotRecord, bool) {
	switch {
	case name == "parity":
		return slotRecord{Name: name, Type: "Parity", Index: "0"}, true
	case name == "parity2":
		return slotRecord{Name: name, Type: "Parity", Index: "29"}, true
	case strings.HasPrefix(name, "disk"):
		n, err := strconv.Atoi(strings.TrimPrefix(name, "disk"))
		if err == nil && n >= 1 && n <= 28 {
			return slotRecord{Name: name, Type: "Data", Index: strconv.Itoa(n)}, true
		}
	}
	return slotRecord{}, false
}
func (s slotRecord) pool() string {
	if s.Type != "Cache" {
		return ""
	}
	p, _, _ := strings.Cut(s.Name, "~")
	return strings.TrimRight(p, "0123456789")
}

type topologyState struct {
	dedicatedBoot bool // Canonical cache/flash aliases for the same internal boot device.
	state         map[string]string
	slots         map[string]slotRecord
	byID          map[string]slotRecord
}

func (n NativeStorage) topologyState() (topologyState, error) {
	t := topologyState{slots: map[string]slotRecord{}, byID: map[string]slotRecord{}}
	var e error
	t.state, e = n.arrayStatus()
	if e != nil || t.state["mdState"] == "" || t.state["fsState"] == "" {
		return t, errTarget
	}
	rows, e := n.diskRecords()
	if e != nil {
		return t, e
	}
	// Internal boot exposes the protected pool and flash slots for the same
	// physical disk. Keep both assignments, and index the canonical flash slot
	// once for physical identifiers. Every other duplicate is ambiguous.
	t.dedicatedBoot = rows["boot"]["bootPool"] == "dedicated" && sameInternalBoot(rows["boot"], rows["flash"])
	idxs := map[string]bool{}
	devs := map[string]bool{}
	for name, row := range rows {
		if name == "" {
			continue
		}
		s := slotRecord{name, row["type"], row["id"], row["idSb"], row["device"], row["idx"], row["status"], row["fsStatus"], row["fsType"], row["bootPool"], row["uuid"], row["fsUUID"]}
		if row["name"] != "" && row["name"] != name {
			return t, errTarget
		}
		if _, e := strconv.ParseUint(s.Index, 10, 16); e != nil || idxs[s.Index] {
			return t, errTarget
		}
		idxs[s.Index] = true
		if name == "boot" && t.dedicatedBoot {
			t.slots[name] = s
			continue
		}
		if s.ID != "" {
			if !safe(s.ID) || t.byID[s.ID].Name != "" {
				return t, errTarget
			}
			t.byID[s.ID] = s
		}
		if s.Device != "" {
			if !safe(s.Device) || devs[s.Device] {
				return t, errTarget
			}
			devs[s.Device] = true
		}
		t.slots[name] = s
	}
	if len(t.slots) == 0 {
		return t, errTarget
	}
	return t, nil
}
func (t topologyState) stopped() bool { return t.state["fsState"] == "Stopped" }
func (t topologyState) started() bool {
	return t.state["fsState"] == "Started" && t.state["mdState"] == "STARTED"
}

// Dedicated internal boot stays mounted independently of array lifecycle.
func (t topologyState) arrayMember(s slotRecord) bool {
	return (s.array() || s.Type == "Cache") && !(t.dedicatedBoot && s.Name == "boot")
}
func (t topologyState) ids(accept func(slotRecord) bool, saved bool) ([]string, error) {
	list := map[string]bool{}
	for _, s := range t.slots {
		if !accept(s) {
			continue
		}
		if s.protected() {
			return nil, errTarget
		}
		if s.ID != "" {
			if s.Device == "" && !saved {
				return nil, errTarget
			}
			list[s.ID] = true
		}
		if s.SavedID != "" && s.SavedID != s.ID {
			if !saved || !safe(s.SavedID) {
				return nil, errTarget
			}
			list[s.SavedID] = true
		}
	}
	return slices.Sorted(maps.Keys(list)), nil
}
func (t topologyState) assignments() map[string]string {
	out := map[string]string{}
	for k, s := range t.slots {
		out[k] = s.Type + "\x00" + s.Index + "\x00" + s.ID + "\x00" + s.SavedID + "\x00" + s.Device + "\x00" + s.Boot
	}
	return out
}

type topologyPlan struct {
	before                                             topologyState
	action, target, slot, device, generation, metadata string
	members, formatted                                 []string
	params                                             url.Values
	extra                                              map[string]string
}

func topologyRequest(action string, in map[string]any) ([]string, []string, error) {
	wf, _, _ := strings.CutLast(action, ".")
	a, ok := catalog.Find(wf, action)
	if !ok || !catalog.StorageTopologyAction(action) {
		return nil, nil, errTarget
	}
	grants, e := a.Targets(in)
	if e != nil {
		return nil, nil, e
	}
	var members []string
	for _, v := range in["members"].([]any) {
		members = append(members, v.(string))
	}
	slices.Sort(members)
	return grants, members, nil
}
func (n NativeStorage) prepareTopology(ctx context.Context, action string, in map[string]any) (topologyPlan, error) {
	_, members, e := topologyRequest(action, in)
	p := topologyPlan{action: action, members: members, params: url.Values{}, extra: map[string]string{}}
	if e != nil {
		return p, e
	}
	p.target, _ = in["target"].(string)
	t, e := n.topologyState()
	if e != nil {
		return p, e
	}
	p.before = t
	var actual []string
	switch action {
	case "storage.array.maintenance_mode.start", "storage.array.new_config":
		if !t.stopped() {
			return p, fmt.Errorf("plan stopped(%q/%q): %w", t.state["mdState"], t.state["fsState"], errTarget)
		}
		actual, e = t.ids(t.arrayMember, true)
		if e != nil {
			return p, e
		}
		if action == "storage.array.new_config" {
			if t.state["mdState"] == "NEW_ARRAY" {
				return p, fmt.Errorf("plan already NEW_ARRAY: %w", errTarget)
			}
			if t.dedicatedBoot && in["preserve_pools"] != true {
				return p, fmt.Errorf("plan dedicated boot without preserve_pools: %w", errTarget)
			}
			b, e := regular(n.adminPath("/boot/config/super.dat"))
			if e != nil || len(b) == 0 {
				return p, fmt.Errorf("plan superblock unreadable (%v, %d bytes): %w", e, len(b), errTarget)
			}
			p.metadata = disk.Hash(b)
			p.params.Set("cmdInit", "Apply")
			if in["preserve_array"] == true {
				p.params.Set("preserveArray", "yes")
			}
			if in["preserve_pools"] == true {
				p.params.Set("preserveCache", "yes")
			}
		} else {
			if !slices.Contains([]string{"STOPPED", "STARTED"}, t.state["mdState"]) || t.state["configValid"] != "yes" || t.blocked() || t.state["mdNumMissing"] != "0" || strings.HasPrefix(t.state["mdResyncAction"], "recon") || strings.HasPrefix(t.state["mdResyncAction"], "clear") {
				return p, errTarget
			}
			p.params.Set("startMode", "Maintenance")
			p.params.Set("cmdStart", "Start")
			p.params.Set("startState", t.state["mdState"])
		}
	case "storage.disk.slot.assign", "storage.disk.slot.unassign", "storage.pool.disk.assign", "storage.pool.disk.unassign":
		actual, e = n.prepareSlot(&p, in)
	case "storage.pool.create", "storage.pool.remove", "storage.pool.erase", "storage.disk.wipe":
		actual, e = n.preparePoolOrWipe(ctx, &p, in)
	case "storage.disk.format", "storage.disk.clear", "storage.disk.rebuild.start", "storage.disk.rebuild.cancel":
		actual, e = n.prepareArrayWork(ctx, &p)
	default:
		return p, errTarget
	}
	if e != nil || !slices.Equal(actual, members) {
		return p, fmt.Errorf("plan members mismatch actual=%v members=%v err=%v: %w", actual, members, e, errTarget)
	}
	for _, id := range actual {
		device := t.byID[id].Device
		if id == p.device && p.extra["unassigned_device"] != "" {
			device = p.extra["unassigned_device"]
		}
		if device == "" {
			continue
		} // Saved IDs of absent members still need authorization.
		identity, err := n.physicalGeneration(id, device)
		if err != nil {
			return p, err
		}
		p.extra["identity:"+id] = identity
	}
	// I/O counters change continuously. The identity, state, mask and command
	// arguments relevant to this operation must match the approved generation.
	s := selected(t.state, "mdState", "fsState", "startMode", "configValid", "sbEvents", "sbSynced", "fsUnmountableMask", "fsNumUnmountable", "mdResyncAction", "mdResyncSize", "mdNumDisabled", "mdNumInvalid", "mdNumMissing")
	p.generation = storageDigest([]any{s, t.slots, p.params, p.members, p.formatted, p.metadata, p.extra})
	return p, nil
}
func (n NativeStorage) TopologyVersion(ctx context.Context, action string, in map[string]any) (string, error) {
	p, e := n.prepareTopology(ctx, action, in)
	return p.generation, e
}
func (n NativeStorage) ChangeTopology(ctx context.Context, action string, in map[string]any, expected string) (Reference, error) {
	grants, _, e := topologyRequest(action, in)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	if e = authorize(ctx, action, grants...); e != nil {
		return Reference{}, e
	}
	p, e := n.prepareTopology(ctx, action, in)
	if e != nil || p.generation != expected || expected == "" {
		return Reference{}, errors.Join(ErrNotApplied, errTarget)
	}
	if _, e = n.tool.run(ctx, emcmd, p.params.Encode()); e != nil {
		return Reference{}, e
	}
	return waitStorage(ctx, func(ctx context.Context) (Reference, bool) {
		t, e := n.topologyState()
		if e != nil {
			return Reference{}, false
		}
		observed, e := n.topologyReadback(ctx, p, t, in)
		if e != nil {
			return Reference{}, false
		}
		observed["members"] = strings.Join(p.members, ",")
		return Reference{Ref: storageDigest(observed), Values: observed}, true
	})
}

func (n NativeStorage) prepareSlot(p *topologyPlan, in map[string]any) ([]string, error) {
	t := p.before
	if !t.stopped() {
		return nil, errTarget
	}
	p.device = p.target
	pool := strings.HasPrefix(p.action, "storage.pool.")
	var actual []string
	if pool {
		p.device = in["disk"].(string)
		idx := int(in["slot"].(float64))
		p.slot = p.target
		if idx > 1 {
			p.slot += strconv.Itoa(idx)
		}
		var e error
		actual, e = t.ids(func(s slotRecord) bool { return s.pool() == p.target }, true)
		if e != nil {
			return nil, e
		}
	} else {
		p.slot = in["slot"].(string)
	}
	slot, ok := t.slots[p.slot]
	if !ok && strings.HasSuffix(p.action, ".assign") {
		// emhttpd lists only configured slots; an empty canonical slot can
		// still be assigned through the same emcmd path.
		if s, known := canonicalArraySlot(p.slot); known {
			t.slots[p.slot] = s
			slot, ok = s, true
		}
	}
	if !ok || slot.protected() || pool && slot.pool() != p.target || !pool && !slot.array() {
		return nil, errTarget
	}
	if slot.SavedID != "" && !slices.Contains(actual, slot.SavedID) {
		actual = append(actual, slot.SavedID)
	}
	assign := strings.HasSuffix(p.action, ".assign")
	id := ""
	if assign {
		if slot.ID != "" {
			return nil, errTarget
		}
		buf, e := regular(n.adminPath("/var/local/emhttp/devs.ini"))
		if e != nil {
			return nil, e
		}
		dev, e := matchDevice(parseINI(string(buf)), p.device)
		if e != nil || dev["type"] == "Boot" || dev["bootPool"] != "" && dev["bootPool"] != "no" {
			return nil, errTarget
		}
		for _, s := range t.slots {
			if s.ID == p.device || s.Device == dev["device"] || s.SavedID == p.device && s.Name != p.slot {
				return nil, errTarget
			}
		}
		p.extra["unassigned_device"] = dev["device"]
		id = p.device
	} else if slot.ID != p.device {
		return nil, errTarget
	}
	if !slices.Contains(actual, p.device) {
		actual = append(actual, p.device)
	}
	slices.Sort(actual)
	p.params.Set("changeDevice", "apply")
	p.params.Set("slotId."+slot.Index, id)
	return actual, nil
}

func (n NativeStorage) preparePoolOrWipe(ctx context.Context, p *topologyPlan, in map[string]any) ([]string, error) {
	t := p.before
	var ids []string
	if p.action == "storage.disk.wipe" {
		s, ok := t.byID[p.target]
		if !ok || s.Type != "Data" || s.protected() || s.Device == "" {
			return nil, errTarget
		}
		if !(t.stopped() && s.Status == "DISK_NEW" || t.started() && t.state["startMode"] == "Maintenance") || s.FSStatus == "Mounted" {
			return nil, errTarget
		}
		p.slot = s.Name
		ids = []string{s.ID}
	} else {
		var e error
		ids, e = t.ids(func(s slotRecord) bool { return s.pool() == p.target }, true)
		if e != nil {
			return nil, e
		}
		leader, exists := t.slots[p.target]
		switch p.action {
		case "storage.pool.create":
			if exists || !t.stopped() || !n.poolNameAvailable(p.target, t.state["reservedNames"]) {
				return nil, errTarget
			}
			count := int(in["slots"].(float64))
			max, e := strconv.Atoi(t.state["MAX_CACHESZ"])
			if e != nil || count > max {
				return nil, errTarget
			}
			p.params.Set("changeSlots", "apply")
			p.params.Set("poolName", p.target)
			p.params.Set("poolSlots", strconv.Itoa(count))
			return ids, nil
		case "storage.pool.remove":
			if !exists || !t.stopped() || leader.pool() != p.target || len(ids) != 0 {
				return nil, errTarget
			}
			p.params.Set("changeSlots", "apply")
			p.params.Set("poolName", p.target)
			p.params.Set("poolSlots", "0")
			return ids, nil
		case "storage.pool.erase":
			if !exists || leader.pool() != p.target || len(ids) == 0 || !(t.stopped() || t.started() && t.state["startMode"] == "Maintenance") {
				return nil, errTarget
			}
			p.slot = p.target
		}
	}
	signatures := 0
	for _, id := range ids {
		s, ok := t.byID[id]
		if !ok || s.FSStatus == "Mounted" || s.Device == "" {
			return nil, errTarget
		}
		count, stamp, e := n.deviceSignatures(ctx, s.Device)
		if e != nil {
			return nil, e
		}
		signatures += count
		p.extra[id] = stamp
	}
	if signatures == 0 {
		return nil, errTarget
	}
	p.params.Set("cmdWipefs", p.slot)
	return ids, nil
}
func (n NativeStorage) poolNameAvailable(name, reserved string) bool {
	if reserved == "" {
		return false
	}
	for _, word := range strings.Split(strings.ToLower(reserved), ",") {
		v := strings.TrimSpace(word)
		if v == name || strings.HasSuffix(v, "*") && strings.HasPrefix(name, strings.TrimSuffix(v, "*")) || slices.Contains([]string{"mirror", "raidz", "draid", "spare"}, v) && strings.HasPrefix(name, v) {
			return false
		}
	}
	files, e := os.ReadDir(n.adminPath("/boot/config/shares"))
	if e != nil {
		return false
	}
	for _, f := range files {
		if strings.EqualFold(f.Name(), name+".cfg") {
			return false
		}
	}
	return true
}

func (n NativeStorage) prepareArrayWork(ctx context.Context, p *topologyPlan) ([]string, error) {
	t := p.before
	if !t.started() || t.state["startMode"] != "Normal" {
		return nil, errTarget
	}
	anchor, ok := t.byID[p.target]
	if !ok || anchor.protected() {
		return nil, errTarget
	}
	native, e := n.mdStatus(ctx)
	if e != nil || native["mdState"] != "STARTED" {
		return nil, errTarget
	}
	running, e := strconv.ParseUint(native["mdResync"], 10, 64)
	if e != nil {
		return nil, errTarget
	}
	position, e := strconv.ParseUint(native["mdResyncPos"], 10, 64)
	if e != nil {
		return nil, errTarget
	}
	active := running > 0 || position > 0
	kind := strings.Fields(native["mdResyncAction"])
	if native["mdResyncAction"] != t.state["mdResyncAction"] || active != (p.action == "storage.disk.rebuild.cancel") {
		return nil, errTarget
	}
	p.extra["native_operation"] = native["mdResyncAction"]
	p.extra["native_epoch"] = native["sbSynced"]
	p.extra["active"] = strconv.FormatBool(active)
	p.params.Set("startState", t.state["mdState"])
	if p.action == "storage.disk.format" {
		pools := map[string]bool{}
		roots := map[string]bool{}
		data := false
		for _, s := range t.slots {
			if strings.HasPrefix(s.FSStatus, "Unmountable") {
				if s.protected() || s.ID == "" {
					return nil, errTarget
				}
				roots[s.Name] = true
				if s.Type == "Data" {
					data = true
				} else if s.pool() != "" {
					pools[s.pool()] = true
				} else {
					return nil, errTarget
				}
			}
		}
		n, e := strconv.Atoi(t.state["fsNumUnmountable"])
		if e != nil || n != len(roots) || n == 0 || t.state["fsUnmountableMask"] == "" {
			return nil, errTarget
		}
		if !roots[anchor.Name] && !pools[anchor.pool()] {
			return nil, errTarget
		}
		p.formatted = slices.Sorted(maps.Keys(roots))
		p.params.Set("cmdFormat", "Format")
		p.params.Set("unmountable_mask", t.state["fsUnmountableMask"])
		return t.ids(func(s slotRecord) bool { return roots[s.Name] || pools[s.pool()] || data && s.Type == "Parity" }, false)
	}
	if anchor.Type != "Data" || len(kind) == 0 {
		return nil, errTarget
	}
	switch p.action {
	case "storage.disk.clear":
		if kind[0] != "clear" || anchor.Status != "DISK_NEW" {
			return nil, errTarget
		}
		p.params.Set("cmdCheckClear", "Clear")
	case "storage.disk.rebuild.start", "storage.disk.rebuild.cancel":
		if len(kind) < 2 || kind[0] != "recon" || kind[1] == "P" || kind[1] == "Q" || !slices.Contains([]string{"DISK_INVALID", "DISK_DSBL_NEW", "DISK_WRONG"}, anchor.Status) {
			return nil, errTarget
		}
		if p.action == "storage.disk.rebuild.start" {
			p.params.Set("cmdCheckSync", "Sync")
		} else {
			p.params.Set("cmdCheckCancel", "")
		}
	}
	return t.ids(func(s slotRecord) bool { return s.array() }, true)
}

func preservedAssignments(before, after topologyState, ignore func(string, slotRecord) bool) bool {
	prev, next := before.assignments(), after.assignments()
	for name, s := range before.slots {
		if ignore(name, s) {
			delete(prev, name)
			delete(next, name)
		}
	}
	for name, s := range after.slots {
		if ignore(name, s) {
			delete(prev, name)
			delete(next, name)
		}
	}
	return maps.Equal(prev, next)
}

// Adding a pool inserts a contiguous run into emhttp's numeric indexes. On
// removal the same run closes up. The names and identities of existing slots
// remain fixed, including the flash slot for the internal boot device.
func preservedPoolLayout(with, without topologyState, pool string) bool {
	leader, ok := with.slots[pool]
	if !ok || leader.pool() != pool {
		return false
	}
	first, err := strconv.Atoi(leader.Index)
	if err != nil {
		return false
	}
	count := len(with.slots) - len(without.slots)
	if count < 1 {
		return false
	}
	normalized := topologyState{slots: maps.Clone(with.slots)}
	for offset := range count {
		name := pool
		if offset > 0 {
			name += strconv.Itoa(offset + 1)
		}
		s := normalized.slots[name]
		if s.pool() != pool || s.Index != strconv.Itoa(first+offset) || s.protected() || s.ID != "" || s.SavedID != "" || s.Device != "" {
			return false
		}
		delete(normalized.slots, name)
	}
	for name, s := range without.slots {
		idx, err := strconv.Atoi(s.Index)
		if err != nil {
			return false
		}
		if idx >= first && (s.Type == "Cache" || s.Type == "Boot" || s.Type == "Flash") {
			current := normalized.slots[name]
			if current.Index != strconv.Itoa(idx+count) {
				return false
			}
			current.Index = s.Index
			normalized.slots[name] = current
		}
	}
	return maps.Equal(normalized.assignments(), without.assignments())
}

func (n NativeStorage) topologyReadback(ctx context.Context, p topologyPlan, now topologyState, in map[string]any) (map[string]string, error) {
	r := map[string]string{"md_state": now.state["mdState"], "fs_state": now.state["fsState"]}
	stable := func(slot string, s slotRecord) bool { return false }
	if p.before.dedicatedBoot && (p.action == "storage.array.maintenance_mode.start" || p.action == "storage.array.new_config") {
		boot, previous := now.slots["boot"], p.before.slots["boot"]
		// cmdInit rewrites the superblock, so the boot pool identifiers it
		// carried are gone afterwards; only the mount state must survive.
		identifiers := p.action == "storage.array.maintenance_mode.start" &&
			(boot.PoolUUID != previous.PoolUUID || boot.FSUUID != previous.FSUUID)
		if !now.dedicatedBoot || boot.FSStatus != previous.FSStatus || identifiers {
			return nil, errTarget
		}
	}
	switch p.action {
	case "storage.array.maintenance_mode.start":
		if !now.started() || now.state["startMode"] != "Maintenance" {
			return nil, errTarget
		}
		for _, s := range now.slots {
			if now.arrayMember(s) && s.FSStatus == "Mounted" {
				return nil, errTarget
			}
		}
		mounts, e := os.ReadFile(n.adminPath("/proc/self/mountinfo"))
		if e != nil {
			return nil, e
		}
		var valid bool
		for _, line := range strings.Split(string(mounts), "\n") {
			if line == "" {
				continue
			}
			f := strings.Fields(line)
			if len(f) < 7 || !strings.Contains(line, " - ") {
				return nil, errTarget
			}
			valid = true
			for _, slot := range now.slots {
				if now.arrayMember(slot) {
					mp := "/mnt/" + slot.Name
					if f[4] == mp || strings.HasPrefix(f[4], mp+"/") {
						return nil, errTarget
					}
				}
			}
		}
		if !valid {
			return nil, errTarget
		}
		r["start_mode"] = "Maintenance"
	case "storage.array.new_config":
		// cmdInit clears the superblock; emhttpd reports NEW_ARRAY, which is a
		// stopped array without a config, so stopped() cannot apply here.
		if now.state["mdState"] != "NEW_ARRAY" {
			return nil, fmt.Errorf("readback state %q: %w", now.state["mdState"], errTarget)
		}
		path := n.adminPath("/boot/config/super.dat")
		digest := "absent"
		_, e := os.Lstat(path)
		if e == nil {
			data, err := regular(path)
			if err != nil || len(data) == 0 {
				return nil, errTarget
			}
			digest = disk.Hash(data)
		} else if !errors.Is(e, os.ErrNotExist) {
			return nil, e
		}
		if digest == p.metadata {
			return nil, fmt.Errorf("readback superblock unchanged: %w", errTarget)
		}
		r["super_digest"] = digest
		// cmdInit wipes both the superblock and the disk.cfg assignments, so the
		// preserved set cannot be re-read here; the next start rebuilds it. Only
		// a slot that still reports an unexpected live id is a contradiction.
		_ = in["preserve_array"]
		for name, s := range now.slots {
			if now.arrayMember(s) && s.ID != "" && p.before.slots[name].ID != s.ID {
				return nil, fmt.Errorf("readback slot %s id drift: %w", name, errTarget)
			}
		}
		// cmdInit clears every live slot id, so the assignment comparison skips
		// array and pool slots; the boot slot must still keep its assignment,
		// and the NEW_ARRAY state plus the changed superblock carry the rest.
		stable = func(_ string, s slotRecord) bool { return !s.protected() }
	case "storage.disk.slot.assign", "storage.disk.slot.unassign", "storage.pool.disk.assign", "storage.pool.disk.unassign":
		s, ok := now.slots[p.slot]
		if !ok || s.Index != p.before.slots[p.slot].Index || !now.stopped() {
			return nil, errTarget
		}
		if strings.HasSuffix(p.action, ".assign") {
			if s.ID != p.device || s.Device != p.extra["unassigned_device"] {
				return nil, errTarget
			}
		} else if s.ID != "" {
			return nil, errTarget
		}
		stable = func(slot string, _ slotRecord) bool { return slot == p.slot }
		r["slot"] = p.slot
		r["assigned_id"] = s.ID
	case "storage.pool.create", "storage.pool.remove":
		slots := 0
		for _, s := range now.slots {
			if s.pool() == p.target {
				if s.ID != "" || s.SavedID != "" || s.protected() {
					return nil, errTarget
				}
				slots++
			}
		}
		want := 0
		if p.action == "storage.pool.create" {
			want = int(in["slots"].(float64))
		}
		if p.action == "storage.pool.create" {
			for i := 1; i <= want; i++ {
				name := p.target
				if i > 1 {
					name += strconv.Itoa(i)
				}
				if now.slots[name].Type != "Cache" {
					return nil, errTarget
				}
			}
		}
		if slots != want || !now.stopped() {
			return nil, errTarget
		}
		with, without := now, p.before
		if p.action == "storage.pool.remove" {
			with, without = p.before, now
		}
		if !preservedPoolLayout(with, without, p.target) {
			return nil, errTarget
		}
		r["pool"] = p.target
		r["slots"] = strconv.Itoa(slots)
	case "storage.disk.wipe", "storage.pool.erase":
		for _, id := range p.members {
			s := now.byID[id]
			if s.Device != p.before.byID[id].Device || s.FSStatus == "Mounted" {
				return nil, errTarget
			}
			count, _, e := n.deviceSignatures(ctx, s.Device)
			if e != nil || count != 0 {
				return nil, errTarget
			}
		}
		r["signatures"] = "0"
	case "storage.disk.format":
		for _, root := range p.formatted {
			if now.slots[root].FSStatus != "Mounted" || now.slots[root].FSType == "" {
				return nil, errTarget
			}
		}
		r["mounted"] = strings.Join(p.formatted, ",")
	case "storage.disk.clear", "storage.disk.rebuild.start", "storage.disk.rebuild.cancel":
		native, e := n.mdStatus(ctx)
		if e != nil || native["mdState"] != "STARTED" {
			return nil, errTarget
		}
		run, e := strconv.ParseUint(native["mdResync"], 10, 64)
		if e != nil {
			return nil, e
		}
		pos, e := strconv.ParseUint(native["mdResyncPos"], 10, 64)
		if e != nil {
			return nil, e
		}
		if strings.HasSuffix(p.action, ".cancel") {
			if run != 0 || pos != 0 {
				return nil, errTarget
			}
			r["state"] = "inactive"
		} else {
			if run == 0 || native["mdResyncAction"] != p.extra["native_operation"] {
				return nil, errTarget
			}
			r["state"] = "running"
		}
		r["operation"] = p.extra["native_operation"]
		r["position"] = fmt.Sprint(pos)
	}
	for _, id := range p.members {
		old := p.extra["identity:"+id]
		if old == "" {
			continue
		}
		device := p.before.byID[id].Device
		if id == p.device && p.extra["unassigned_device"] != "" {
			device = p.extra["unassigned_device"]
		}
		current, e := n.physicalGeneration(id, device)
		if e != nil || current != old {
			return nil, errTarget
		}
	}
	if p.action != "storage.pool.create" && p.action != "storage.pool.remove" && !preservedAssignments(p.before, now, stable) {
		return nil, errTarget
	}
	return r, nil
}
