package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// All non-bridge functions affected by vfio-pci-bind.sh must be named in the
// grant. Group numbers are not used as permission keys: they can change on boot.
func requestedVFIOGroup(args map[string]any) ([]string, []string, bool, error) {
	primary, p := args["target"].(string)
	enabled, e := args["enabled"].(bool)
	raw, ok := args["members"].([]any)
	if !ok || !e || !p || !hwBDF.MatchString(primary) || len(raw) == 0 || len(raw) > 64 {
		return nil, nil, false, errTarget
	}
	members := make([]string, 0, len(raw))
	for _, v := range raw {
		bdf, ok := v.(string)
		if !ok || !hwBDF.MatchString(bdf) {
			return nil, nil, false, errTarget
		}
		members = append(members, bdf)
	}
	slices.Sort(members)
	if !slices.Contains(members, primary) || len(slices.Compact(slices.Clone(members))) != len(members) {
		return nil, nil, false, errTarget
	}
	keys := make([]string, len(members))
	for i, id := range members {
		keys[i] = "pci:" + id
	}
	return members, keys, enabled, nil
}

type vfioTopology struct {
	addresses []string
	rows      map[string]map[string]string
	signature string
}

func (n NativeHardware) vfioTopology(addr string) (vfioTopology, error) {
	var g vfioTopology
	var err error
	g.addresses, err = n.vfioEndpoints(addr)
	if err != nil {
		return g, err
	}
	g.rows = map[string]map[string]string{}
	var identity []string
	var group string
	for _, bdf := range g.addresses {
		row, err := n.pciRow(bdf)
		if err != nil {
			return g, err
		}
		if _, err = strconv.ParseUint(row["iommu_group"], 10, 32); err != nil {
			return g, errors.New("missing IOMMU group identity")
		}
		if group == "" {
			group = row["iommu_group"]
		} else if group != row["iommu_group"] {
			return g, errors.New("PCI group changed during inspection")
		}
		g.rows[bdf] = row
		identity = append(identity, bdf+"|"+rowVD(row)+"|"+row["class"])
	}
	g.signature = hash(strings.Join(identity, " "))
	return g, nil
}

type vfioGroupSettings struct {
	cfg            powerFile
	entries        []string
	index          map[string]int
	atBoot         map[string]bool
	bootConfigHash string
}

func (n NativeHardware) readVFIOGroupSettings(g vfioTopology) (vfioGroupSettings, error) {
	s := vfioGroupSettings{index: map[string]int{}, atBoot: map[string]bool{}}
	for i, addr := range g.addresses {
		vd := rowVD(g.rows[addr])
		cfg, err := n.pciConfig(vfioConfig, "BIND", addr, vd)
		if err != nil {
			return s, err
		}
		boot, err := n.pciConfig("/boot/config/vfio-pci.boot", "BIND", addr, vd)
		if err != nil {
			return s, err
		}
		if i == 0 {
			s.cfg = cfg.file
			s.entries = cfg.entries
			s.bootConfigHash = hash(string(boot.file.bytes))
		} else if !bytes.Equal(s.cfg.bytes, cfg.file.bytes) || s.cfg.exists != cfg.file.exists || s.bootConfigHash != hash(string(boot.file.bytes)) {
			return s, errors.New("boot settings changed during group inspection")
		}
		s.index[addr] = cfg.selected
		s.atBoot[addr] = boot.selected >= 0
	}
	return s, nil
}
func (s vfioGroupSettings) desired(g vfioTopology, enabled bool) []byte {
	replacements := map[int]string{}
	var appendEntries []string
	changed := false
	for _, addr := range g.addresses {
		idx := s.index[addr]
		if !enabled {
			if idx >= 0 {
				replacements[idx] = ""
				changed = true
			}
			continue
		}
		entry := addr + "|" + rowVD(g.rows[addr])
		if idx < 0 {
			appendEntries = append(appendEntries, entry)
			changed = true
		} else if s.entries[idx] != entry {
			replacements[idx] = entry
			changed = true
		}
	}
	if !changed {
		return s.cfg.bytes
	}
	entries := make([]string, 0, len(s.entries)+len(appendEntries))
	for i, entry := range s.entries {
		if v, ok := replacements[i]; ok {
			if v != "" {
				entries = append(entries, v)
			}
		} else {
			entries = append(entries, entry)
		}
	}
	entries = append(entries, appendEntries...)
	return []byte("BIND=" + strings.Join(entries, " ") + "\n")
}

type vfioGroupPlan struct {
	topology vfioTopology
	settings vfioGroupSettings
	boot     string
}

func (n NativeHardware) inspectVFIOGroup(ctx context.Context, primary string, members []string, enabled bool) (vfioGroupPlan, error) {
	var p vfioGroupPlan
	var err error
	p.topology, err = n.vfioTopology(primary)
	if err != nil {
		return p, err
	}
	if !slices.Equal(members, p.topology.addresses) {
		return p, errors.New("requested endpoints differ from IOMMU group's affected functions")
	}
	for _, addr := range members {
		if err = n.vfioDeviceIdle(ctx, p.topology.rows[addr], enabled); err != nil {
			return p, err
		}
	}
	p.boot, err = file(n.hwPath("/proc/sys/kernel/random/boot_id"))
	if err != nil || p.boot == "" {
		return p, errTarget
	}
	p.settings, err = n.readVFIOGroupSettings(p.topology)
	return p, err
}
func (n NativeHardware) VFIOGroupVersion(ctx context.Context, key string, args map[string]any) (string, error) {
	members, keys, enabled, err := requestedVFIOGroup(args)
	if err != nil || !slices.Contains(keys, key) {
		return "", errors.Join(ErrNotApplied, errTarget)
	}
	p, err := n.inspectVFIOGroup(ctx, args["target"].(string), members, enabled)
	if err != nil {
		return "", errors.Join(ErrNotApplied, err)
	}
	data, err := json.Marshal([]any{key, enabled, p.boot, p.topology.rows, p.settings.cfg.exists, hash(string(p.settings.cfg.bytes)), p.settings.bootConfigHash})
	if err != nil {
		return "", err
	}
	return hash(string(data)), nil
}
func (n NativeHardware) ChangeVFIOGroup(ctx context.Context, args map[string]any) (map[string]map[string]any, error) {
	members, keys, enabled, err := requestedVFIOGroup(args)
	if err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	if err = authorize(ctx, pciVFIOAction, keys...); err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	primary := args["target"].(string)
	p, err := n.inspectVFIOGroup(ctx, primary, members, enabled)
	if err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	next := p.settings.desired(p.topology, enabled)
	if !bytes.Equal(next, p.settings.cfg.bytes) {
		if err = p.settings.cfg.write(next); err != nil {
			return nil, err
		}
	}
	observed, err := n.vfioTopology(primary)
	if err != nil || observed.signature != p.topology.signature {
		return nil, errors.New("affected PCI endpoints changed during update")
	}
	settings, err := n.readVFIOGroupSettings(observed)
	if err != nil {
		return nil, err
	}
	afterBoot, err := file(n.hwPath("/proc/sys/kernel/random/boot_id"))
	if err != nil || afterBoot != p.boot {
		return nil, errors.New("boot changed during group update")
	}
	receipts := map[string]map[string]any{}
	for _, addr := range members {
		saved := settings.index[addr] >= 0
		if saved != enabled {
			return nil, errors.New("group VFIO settings differ after update")
		}
		ev := vfioEvidence(p.boot, observed.rows[addr], enabled, saved, settings.atBoot[addr])
		ev["group_identity"] = observed.signature
		receipts["pci:"+addr] = ev
	}
	return receipts, nil
}
