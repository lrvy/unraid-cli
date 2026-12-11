package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// 7.4.1's QEMU registry may omit the UUID. Require the actual checkpoint to
// be attached to this guest's verified disk chain, or stored in its UUID
// directory, before exposing or changing such a record.
func (n NativeVMs) legacySnapshotOwned(ctx context.Context, id string, def managedVMXML, r externalRecord) bool {
	if r.Method != "QEMU" || len(r.Disks) == 0 {
		return false
	}
	cfg, e := regular(n.vmPath("/boot/config/domain.cfg"))
	if e != nil {
		return false
	}
	root := strings.TrimSuffix(parseINI(string(cfg))[""]["DOMAINDIR"], "/")
	if !strings.HasPrefix(root, "/mnt/") || filepath.Clean(root) != root {
		return false
	}
	proved := false
	for _, item := range r.Disks {
		if item.Attr["snapshot"] == "no" {
			continue
		}
		file := item.Source.Attr["file"]
		drive := item.Attr["name"]
		claimed := r.Backing[drive]
		if len(claimed) < 2 || claimed[0] != file {
			return false
		}
		dir := filepath.Dir(file)
		stem := strings.TrimSuffix(filepath.Base(file), "."+r.Name+"qcow2")
		v := externalVolume{drive: drive, dir: dir, stem: stem}
		if !safe(drive) || !safe(stem) || v.snapshotAt(file) != r.Name {
			return false
		}
		if dir != filepath.Join(root, id) && (!safe(def.Name) || dir != filepath.Join(root, def.Name)) {
			return false
		}
		chain, e := n.externalChainMode(ctx, v, file, "qcow2", true)
		if e != nil || !slices.Equal(imagePaths(chain), claimed) {
			return false
		}
		proved = true
		if dir == filepath.Join(root, id) {
			continue
		}
		found := false
		for _, disk := range def.Disks {
			if disk.Target.Dev != drive || disk.Device != "disk" {
				continue
			}
			path := disk.Source.File
			kind := "qcow2"
			if filepath.Ext(path) == ".raw" {
				kind = "raw"
			}
			live, e := n.externalChainMode(ctx, v, path, kind, true)
			if e == nil && slices.Contains(imagePaths(live), file) {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return proved
}
func imageReferences(info imageObservation) bool {
	return info.Data != "" || info.Specific.Data.DataFile != ""
}

type imageObservation struct {
	Format        string `json:"format"`
	Size          int64  `json:"virtual-size"`
	Backing       string `json:"full-backing-filename"`
	BackingName   string `json:"backing-filename"`
	BackingFormat string `json:"backing-filename-format"`
	Data          string `json:"data-file"`
	Specific      struct {
		Data struct {
			DataFile string `json:"data-file"`
		} `json:"data"`
	} `json:"format-specific"`
}

func (n NativeVMs) observeImage(ctx context.Context, path, kind string, shared bool) (imageObservation, os.FileInfo, error) {
	var i imageObservation
	local := n.vmPath(path)
	real, e := filepath.EvalSymlinks(local)
	if e != nil || real != local {
		return i, nil, errTarget
	}
	st, e := os.Lstat(local)
	if e != nil || !st.Mode().IsRegular() {
		return i, nil, errTarget
	}
	args := []string{"info", "-f", kind, "--output=json"}
	if shared {
		args = append(args, "-U")
	}
	args = append(args, local)
	raw, e := n.tool.run(ctx, qemuImg, args...)
	if e != nil {
		return i, nil, e
	}
	if json.Unmarshal([]byte(raw), &i) != nil || i.Format != kind || i.Size <= 0 || imageReferences(i) || i.Backing == "" && i.BackingName != "" {
		return i, nil, errTarget
	}
	return i, st, nil
}
func imagePaths(chain []externalImageLayer) []string {
	out := make([]string, len(chain))
	for i, v := range chain {
		out[i] = v.path
	}
	return out
}
func (v externalVolume) snapshotAt(path string) string {
	if filepath.Dir(path) != v.dir {
		return ""
	}
	b := filepath.Base(path)
	prefix := v.stem + "."
	if !strings.HasPrefix(b, prefix) || !strings.HasSuffix(b, "qcow2") {
		return ""
	}
	name := strings.TrimSuffix(strings.TrimPrefix(b, prefix), "qcow2")
	if !externalName.MatchString(name) {
		return ""
	}
	return name
}

// Inspect one image at a time with an explicit file driver. Validate each
// parent in the same assigned disk directory before opening it as a new image.
func (n NativeVMs) externalChain(ctx context.Context, v externalVolume, top, kind string) ([]externalImageLayer, error) {
	return n.externalChainMode(ctx, v, top, kind, false)
}

func (n NativeVMs) externalChainMode(ctx context.Context, v externalVolume, top, kind string, live bool) ([]externalImageLayer, error) {
	var chain []externalImageLayer
	seen := map[string]bool{}
	for path := top; path != ""; {
		if len(chain) >= 128 || seen[path] || filepath.Clean(path) != path || filepath.Dir(path) != v.dir || kind != "qcow2" && kind != "raw" {
			return nil, errTarget
		}
		snap := v.snapshotAt(path)
		if snap == "" && path != filepath.Join(v.dir, v.stem+"."+kind) && path != filepath.Join(v.dir, v.stem+".img") {
			return nil, errTarget
		}
		if snap != "" && kind != "qcow2" {
			return nil, errTarget
		}
		seen[path] = true
		info, st, e := n.observeImage(ctx, path, kind, live)
		if e != nil {
			return nil, e
		}
		stat := st.Sys().(*syscall.Stat_t)
		if stat.Nlink != 1 {
			return nil, errTarget
		}
		stamp := fmt.Sprintf("%d:%d:%d:%d:%d", stat.Dev, stat.Ino, st.Size(), st.ModTime().UnixNano(), info.Size)
		if live && len(chain) == 0 {
			stamp = fmt.Sprintf("%d:%d:%d", stat.Dev, stat.Ino, info.Size)
		}
		chain = append(chain, externalImageLayer{path, kind, stamp})
		if (snap == "") != (info.Backing == "") {
			return nil, errTarget
		}
		path = info.Backing
		kind = info.BackingFormat
		if kind == "" && path != "" {
			if v.snapshotAt(path) != "" || filepath.Ext(path) == ".qcow2" {
				kind = "qcow2"
			} else if filepath.Ext(path) == ".raw" {
				kind = "raw"
			}
		}
	}
	return chain, nil
}

func offlineRecord(r externalRecord, id, name string) bool {
	return (r.UUID == "" || r.UUID == id) && r.Name == name && r.Method == "QEMU" && ((r.State == "shutoff" || r.State == "disk-snapshot") && (r.Memory["@attributes"]["snapshot"] == "" || r.Memory["@attributes"]["snapshot"] == "no") || r.State == "running" && r.Memory["@attributes"]["snapshot"] == "external")
}
func volumeRecorded(r externalRecord, drive string, chain []string) bool {
	if len(chain) < 2 || !slices.Equal(r.Backing[drive], chain) {
		return false
	}
	reverse := slices.Clone(chain)
	slices.Reverse(reverse)
	if !slices.Equal(r.Backing["r"+drive], reverse) {
		return false
	}
	matches := 0
	for _, d := range r.Disks {
		if d.Attr["name"] == drive && d.Attr["snapshot"] == "external" && d.Source.Attr["file"] == chain[0] {
			matches++
		}
	}
	return matches == 1
}
func parentName(v externalVolume) string {
	if len(v.checkpoint) <= 2 {
		return "Base"
	}
	return v.snapshotAt(v.checkpoint[1].path)
}
