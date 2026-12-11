package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// Written before the first native change, then advanced only after checking
// both ZFS and the stock snapshot database. A fresh request must authorize the
// same set, even if an earlier run already retired some of it.
type vmZFSRevert struct {
	UUID, Dataset, DatasetGUID, Scope string
	Generation, TargetGUID, TargetTXG string
	Order                             []string // descending createtxg; last entry is the restore target
	Points, Rows                      map[string]string
	Step                              int
	Phase                             string
}

func (p vmZFSPlan) revertPath() string {
	return filepath.Join(filepath.Dir(p.dbPath), ".unraid-cli-zfs-revert.json")
}

func (p vmZFSPlan) readRevert() (*vmZFSRevert, error) {
	path := p.revertPath()
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 8<<20 {
		return nil, errTarget
	}
	sys := st.Sys().(*syscall.Stat_t)
	if sys.Nlink != 1 || int(sys.Uid) != os.Geteuid() {
		return nil, errTarget
	}
	data, err := regular(path)
	var j vmZFSRevert
	if err != nil || json.Unmarshal(data, &j) != nil {
		return nil, errTarget
	}
	return &j, nil
}

func (p vmZFSPlan) fingerprints() (map[string]string, map[string]string, error) {
	points, rows := map[string]string{}, map[string]string{}
	for name, s := range p.points {
		points[name] = hash(strings.Join([]string{s.guid, s.txg, s.created, s.userrefs, s.clones, s.deferred}, "\x00"))
	}
	for name, raw := range p.records {
		var b bytes.Buffer
		if json.Compact(&b, raw) != nil {
			return nil, nil, errTarget
		}
		rows[name] = hash(b.String())
	}
	return points, rows, nil
}

func (n NativeVMs) prepareZFSAncestor(ctx context.Context, id string, p vmZFSPlan, requested []any, j *vmZFSRevert) (vmZFSPlan, error) {
	if len(requested) == 0 || len(requested) > 30 {
		return p, errTarget
	}
	want := make([]string, len(requested))
	for i, x := range requested {
		name, ok := x.(string)
		if !ok || !externalName.MatchString(name) || name == p.name {
			return p, errTarget
		}
		want[i] = name
	}
	slices.Sort(want)
	if len(slices.Compact(slices.Clone(want))) != len(want) {
		return p, errTarget
	}
	points, rows, err := p.fingerprints()
	if err != nil {
		return p, err
	}
	p.journalExists = j != nil
	if j == nil {
		at := slices.Index(p.names, p.name)
		if at < 0 {
			return p, errTarget
		}
		order := slices.Clone(p.names[at:])
		slices.Reverse(order)
		target := p.points[p.name]
		j = &vmZFSRevert{UUID: id, Dataset: p.dataset, DatasetGUID: p.guid, Scope: p.scope, Generation: p.generation, TargetGUID: target.guid, TargetTXG: target.txg, Order: order, Points: points, Rows: rows, Phase: "ready"}
	}
	p.revert = j
	if j.UUID != id || j.Dataset != p.dataset || j.DatasetGUID != p.guid || j.Scope != p.scope || len(j.Order) != len(want)+1 || j.Order[len(want)] != p.name || j.Step < 0 || j.Step >= len(j.Order) {
		return p, errTarget
	}
	authorized := slices.Clone(j.Order[:len(want)])
	slices.Sort(authorized)
	if !slices.Equal(authorized, want) {
		return p, errTarget
	}
	final := j.Step == len(j.Order)-1
	if j.Phase != "ready" && j.Phase != "retiring" && !(j.Phase == "rolling" && final) {
		return p, errTarget
	}
	if j.Phase != "rolling" && j.Generation != p.generation {
		return p, errTarget
	}
	if !vmZFSNumber(j.TargetGUID, true) || !vmZFSNumber(j.TargetTXG, true) {
		return p, errTarget
	}
	if target, ok := p.points[p.name]; ok && (target.guid != j.TargetGUID || target.txg != j.TargetTXG) {
		return p, errTarget
	}
	// No unlisted native point or DB row may disappear, be replaced, appear,
	// acquire a hold or gain a clone between two independently durable steps.
	expectedPoints, expectedRows := maps.Clone(j.Points), maps.Clone(j.Rows)
	for _, name := range j.Order {
		if expectedPoints[name] == "" || expectedRows[name] == "" {
			return p, errTarget
		}
	}
	for _, done := range j.Order[:j.Step] {
		delete(expectedPoints, done)
		delete(expectedRows, done)
	}
	current := j.Order[j.Step]
	if j.Phase == "retiring" && points[current] == "" {
		delete(expectedPoints, current)
		if rows[current] == "" {
			delete(expectedRows, current)
		}
	}
	if !maps.Equal(expectedPoints, points) || !maps.Equal(expectedRows, rows) {
		return p, errTarget
	}

	for name, raw := range p.records {
		if name == current && j.Phase == "retiring" && points[name] == "" {
			continue
		}
		var r vmZFSRecord
		if !externalName.MatchString(name) || json.Unmarshal(raw, &r) != nil || r.Name != name || !p.validRecord(id, r) {
			return p, errTarget
		}
	}
	// Verify the original newest-first ordering on surviving native points,
	// including cases where a native destroy finished before an agent restart.
	var surviving []string
	var proof []string
	for _, name := range j.Order[j.Step:] {
		point, exists := p.points[name]
		if !exists {
			continue
		}
		surviving = append(surviving, name)
		if point.userrefs != "0" || point.clones != "-" || point.deferred != "off" {
			return p, errTarget
		}
		view := p
		view.name = name
		tree, err := n.vmZFSView(ctx, view)
		if err != nil {
			return p, err
		}
		for _, d := range p.drives {
			proof = append(proof, tree[d.drive].stamp)
		}
	}
	slices.Reverse(surviving)
	if len(surviving) > len(p.names) || !slices.Equal(surviving, p.names[len(p.names)-len(surviving):]) {
		return p, errTarget
	}
	raw, err := json.Marshal(j)
	if err != nil {
		return p, err
	}
	p.version = hash(strings.Join([]string{string(raw), p.generation, p.mountID, hash(string(p.original)), strings.Join(proof, "\x00")}, "\x00"))
	return p, nil
}

func (p vmZFSPlan) saveRevert(j *vmZFSRevert) error {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > 8<<20 {
		return errTarget
	}
	return disk.Write(p.revertPath(), data)
}

// Replace the registry only once the native inventory confirms this step.
func (n NativeVMs) storeZFSRows(p vmZFSPlan) error {
	_, _, current, err := n.externalDB(p.vmName)
	if err != nil || !bytes.Equal(current, p.original) {
		return errTarget
	}
	data, err := json.MarshalIndent(p.records, "", "  ")
	if err != nil {
		return err
	}
	st, err := os.Lstat(p.dbPath)
	switch {
	case errors.Is(err, os.ErrNotExist) && p.original == nil:
		err = disk.Write(p.dbPath, data)
	case err == nil && p.original != nil && st.Mode().IsRegular():
		sys := st.Sys().(*syscall.Stat_t)
		if sys.Nlink != 1 {
			return errTarget
		}
		err = disk.WriteOwned(p.dbPath, data, st.Mode(), int(sys.Uid), int(sys.Gid))
	default:
		return errTarget
	}
	if err != nil {
		return err
	}
	_, _, after, err := n.externalDB(p.vmName)
	if err != nil || !bytes.Equal(data, after) {
		return errTarget
	}
	return nil
}

func (n NativeVMs) revertZFSAncestor(ctx context.Context, id string, in map[string]any, p vmZFSPlan) (Reference, error) {
	activeGeneration := p.generation
	activeMount := p.vmZFSMount
	if !p.journalExists {
		if err := p.saveRevert(p.revert); err != nil {
			return Reference{}, err
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return Reference{}, err
		}
		current, err := n.prepareZFSSnapshot(ctx, "vm.external_snapshot.revert", id, in)
		if err != nil || !current.journalExists || current.generation != activeGeneration || current.vmZFSMount != activeMount {
			return Reference{}, errTarget
		}
		p = current
		j := p.revert
		name := j.Order[j.Step]
		full := p.dataset + "@" + name
		final := j.Step == len(j.Order)-1
		switch j.Phase {
		case "ready":
			j.Phase = "retiring"
			if final {
				j.Phase = "rolling"
			}
		case "rolling":
			// Repeating an interrupted rollback still requires a new plan and
			// every original scope. The target remains until verified.
			if _, err = n.tool.run(ctx, vmZFS, "rollback", full); err != nil {
				return Reference{}, err
			}
			if _, err = n.observeZFSChange(ctx, p, true); err != nil {
				return Reference{}, err
			}
			live, err := n.offlineFSDisks(ctx, id, in)
			if err != nil || live.scope != j.Scope {
				return Reference{}, errTarget
			}
			if err = n.verifyZFSData(ctx, p, live); err != nil {
				return Reference{}, err
			}
			activeGeneration = live.generation
			j.Generation = live.generation
			j.Phase = "retiring"
		case "retiring":
			// Destroy one exact name without recursive flags. A missing point
			// is valid only for the one recorded in-flight operation.
			if _, exists := p.points[name]; exists {
				if _, err = n.tool.run(ctx, vmZFS, "destroy", full); err != nil {
					return Reference{}, err
				}
				changed := p
				changed.name = name
				if _, err = n.observeZFSChange(ctx, changed, false); err != nil {
					return Reference{}, err
				}
				continue
			}
			if _, exists := p.records[name]; exists {
				delete(p.records, name)
				if err = n.storeZFSRows(p); err != nil {
					return Reference{}, err
				}
				continue
			}
			if final {
				if err = os.Remove(p.revertPath()); err != nil {
					return Reference{}, err
				}
				dir, err := os.Open(filepath.Dir(p.dbPath))
				if err != nil {
					return Reference{}, err
				}
				defer dir.Close()
				if err = dir.Sync(); err != nil {
					return Reference{}, err
				}
				return vmReceipt(p.name, map[string]string{"uuid": id, "method": "ZFS", "registered": "false", "snapshot_present": "false", "dataset_guid": p.guid, "snapshot_guid": j.TargetGUID, "createtxg": j.TargetTXG, "drives": strconv.Itoa(len(p.drives)), "newer_retired": strconv.Itoa(len(j.Order) - 1)}), nil
			}
			j.Step++
			j.Phase = "ready"
		}
		if err = p.saveRevert(j); err != nil {
			return Reference{}, err
		}
	}
}
