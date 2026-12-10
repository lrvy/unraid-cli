package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/lrvy/unraid-cli/internal/disk"
	"maps"
	"os/exec"
	"regexp"
	"slices"
	"strings"
)

type NativeStorage struct {
	tool     nativeTool
	disksINI string
}

const mdcmd = "/usr/local/sbin/mdcmd"

func (NativeStorage) Array(ctx context.Context) (Fields, error) {
	v, e := file("/var/local/emhttp/var.ini")
	return selected(parseINI(v)[""], "mdState", "mdNumDisks", "mdNumDisabled", "mdNumInvalid"), e
}
func (n NativeStorage) Parity(ctx context.Context) (Fields, error) {
	s, e := n.tool.run(ctx, mdcmd, "status")
	return selected(parseINI(s)[""], "mdState", "mdResync", "mdResyncPos", "mdResyncAction"), e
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
		s, e := n.tool.run(ctx, mdcmd, "status")
		v := parseINI(s)[""]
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
		return hash(strings.Join(config, "\n")), e
	}
	id, ok := strings.CutPrefix(key, "disk:")
	if !ok {
		return "", errTarget
	}
	row, e := n.device(id)
	return hash(id + "/" + row["device"] + "/" + row["status"]), e
}
func (n NativeStorage) Disks(ctx context.Context, id string) (List[Disk], error) {
	rows, e := n.diskRecords()
	out := List[Disk]{[]Disk{}}
	if e != nil {
		return out, e
	}
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		row := rows[name]
		k := row["id"]
		if k == "" || row["device"] == "" || id != "" && id != k {
			continue
		}
		d, e := matchDevice(rows, k)
		if e != nil {
			return out, e
		}
		s, e := n.tool.run(ctx, "/usr/sbin/smartctl", "-j", "-a", "/dev/"+d["device"])
		var exit *exec.ExitError
		if e != nil && (!errors.As(e, &exit) || exit.ExitCode()&7 != 0) || !json.Valid([]byte(s)) {
			return out, errTarget
		}
		out.Items = append(out.Items, Disk{k, d["device"], json.RawMessage(s)})
	}
	if id != "" && len(out.Items) != 1 {
		return out, errTarget
	}
	return out, nil
}

var taskID = regexp.MustCompile(`^[[:alnum:]][[:alnum:]_.:-]{0,127}$`)

func (n NativeStorage) Maintenance(ctx context.Context, id string, start bool) (Reference, error) {
	if e := authorize(ctx, verb("storage.pool.maintenance", start), "disk:"+id); e != nil {
		return Reference{}, e
	}
	row, e := n.device(id)
	if e != nil {
		return Reference{}, e
	}
	op := "stop"
	if start {
		op = "start"
	}
	s, e := n.tool.run(ctx, mdcmd, "pool", "maintenance", op, row["device"])
	if e != nil || !taskID.MatchString(s) {
		return Reference{}, errTarget
	}
	return Reference{Ref: s}, nil
}
func (n NativeStorage) ChangeParity(ctx context.Context, start bool) (Reference, error) {
	if e := authorize(ctx, verb("storage.parity", start), "host"); e != nil {
		return Reference{}, e
	}
	if _, e := n.Version(ctx, "host"); e != nil {
		return Reference{}, e
	}
	args := []string{"nocheck"}
	if start {
		args = []string{"check", "NOCORRECT"}
	}
	if _, e := n.tool.run(ctx, mdcmd, args...); e != nil {
		return Reference{}, e
	}
	state, e := n.Parity(ctx)
	active, ok := state.Values["mdResync"]
	if e != nil || !ok || (active != "0") != start {
		return Reference{}, errTarget
	}
	b, _ := json.Marshal(state)
	return Reference{Ref: disk.Hash(b)}, nil
}
