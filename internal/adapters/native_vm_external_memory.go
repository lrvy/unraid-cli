package adapters

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// RAM capture and restoration transfer the entire guest memory image. Keep
// small observations on the ordinary 30-second command timeout.
func (n NativeVMs) memoryTransferTool() nativeTool {
	if n.tool != nil {
		return n.tool
	}
	return func(ctx context.Context, path string, args ...string) (string, error) {
		output, err := timedCommandOutput(ctx, 2*time.Hour, path, args...)
		return strings.TrimSpace(output), err
	}
}

func (p externalPlan) memoryFiles() (string, string) {
	dir := p.volumes[0].dir
	return filepath.Join(dir, "memory"+p.name+".mem"), filepath.Join(dir, p.name+".running")
}

func (n NativeVMs) checkMemoryPaths(p externalPlan) error {
	mem, definition := p.memoryFiles()
	for _, v := range p.volumes {
		if v.dir != p.volumes[0].dir {
			return errTarget
		}
	}
	for _, path := range []string{mem, definition} {
		if _, err := os.Lstat(n.vmPath(path)); !errors.Is(err, os.ErrNotExist) {
			return errTarget
		}
	}
	return nil
}

func memoryFileIdentity(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return "", errTarget
	}
	s, err := os.Lstat(path)
	if err != nil || !s.Mode().IsRegular() || s.Size() <= 0 {
		return "", errTarget
	}
	st := s.Sys().(*syscall.Stat_t)
	if st.Nlink != 1 {
		return "", errTarget
	}
	return fmt.Sprintf("%d:%d:%d:%d", st.Dev, st.Ino, s.Size(), s.ModTime().UnixNano()), nil
}

// The file that virsh will restore must be a save image for the same UUID and
// the exact pre-snapshot disks. Reverting uses the current trusted definition
// with freshly forked disk sources, never device XML supplied by the registry.
func (n NativeVMs) savedExternalMemory(ctx context.Context, id string, p externalPlan) (string, error) {
	mem, definition := p.memoryFiles()
	identity, err := memoryFileIdentity(n.vmPath(mem))
	if err != nil {
		return "", err
	}
	xmlIdentity, err := memoryFileIdentity(n.vmPath(definition))
	if err != nil {
		return "", err
	}
	data, err := systemFile(n.vmPath(definition), 8<<20)
	if err != nil {
		return "", err
	}
	saved, err := n.tool.run(ctx, virsh, "save-image-dumpxml", n.vmPath(mem))
	if err != nil {
		return "", err
	}
	for _, raw := range []string{saved, string(data)} {
		var d managedVMXML
		if xml.Unmarshal([]byte(raw), &d) != nil || d.UUID != id {
			return "", errTarget
		}
		disks, err := vmDisks(raw)
		if err != nil || len(disks) != len(p.volumes)+len(p.skip) {
			return "", errTarget
		}
		for _, v := range p.volumes {
			d := disks[v.drive]
			if len(v.checkpoint) < 2 || d.Source.File != v.checkpoint[1].path || d.Driver.Type != v.checkpoint[1].kind {
				return "", errTarget
			}
		}
		for _, drive := range p.skip {
			if disks[drive].Device != "cdrom" {
				return "", errTarget
			}
		}
	}
	return hash(identity + "\x00" + xmlIdentity + "\x00" + saved + "\x00" + string(data)), nil
}

func (n NativeVMs) liveExternalSources(ctx context.Context, id, raw string) (string, error) {
	live, active, err := n.readXML(ctx, id)
	if err != nil || live.Instance == "" || live.Instance == "-1" {
		return "", errTarget
	}
	saved, e := vmDisks(raw)
	if e != nil {
		return "", e
	}
	attached, e := vmDisks(active)
	if e != nil || len(attached) != len(saved) {
		return "", errTarget
	}
	for name, d := range saved {
		v, ok := attached[name]
		if !ok || v.Type != d.Type || v.Device != d.Device || v.Source != d.Source || v.Driver.Type != d.Driver.Type {
			return "", errTarget
		}
	}
	return active, nil
}

func (n NativeVMs) writeRunningDefinition(p externalPlan) (os.FileInfo, error) {
	_, path := p.memoryFiles()
	f, err := os.OpenFile(n.vmPath(path), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	original, statErr := f.Stat()
	_, writeErr := f.WriteString(p.liveXML)
	err = errors.Join(statErr, writeErr, f.Sync(), f.Close())
	if err != nil {
		removeSameVMFile(n.vmPath(path), original)
	}
	return original, err
}

func removeSameVMFile(path string, original os.FileInfo) {
	if current, err := os.Lstat(path); err == nil && original != nil && os.SameFile(original, current) {
		_ = os.Remove(path)
	}
}

// A rejected virsh request need not leave a sidecar blocking a subsequent
// request. Keep every artifact when libvirt might have started the capture.
func (n NativeVMs) retireUnusedRunningDefinition(ctx context.Context, id string, p externalPlan, original os.FileInfo) {
	if original == nil {
		return
	}
	mem, definition := p.memoryFiles()
	files := []string{mem}
	for _, v := range p.volumes {
		files = append(files, v.overlay)
	}
	for _, path := range files {
		if _, err := os.Lstat(n.vmPath(path)); !errors.Is(err, os.ErrNotExist) {
			return
		}
	}
	list, err := n.snapshotNames(ctx, id)
	if err != nil || len(list.Items) != 0 {
		return
	}
	_, raw, err := n.readXML(ctx, id, "--inactive", "--security-info")
	if err != nil || raw != p.xml {
		return
	}
	if _, err = n.liveExternalSources(ctx, id, raw); err == nil {
		removeSameVMFile(n.vmPath(definition), original)
	}
}

func (n NativeVMs) restoreExternalMemory(ctx context.Context, id string, p externalPlan, raw string) error {
	stamp, err := n.savedExternalMemory(ctx, id, p)
	if err != nil || stamp != p.memoryIdentity {
		return errTarget
	}
	mem, _ := p.memoryFiles()
	transfer := n
	transfer.tool = n.memoryTransferTool()
	if err = vmXMLCommand(ctx, transfer, raw, func(xmlfile string) []string {
		return []string{"restore", n.vmPath(mem), "--xml", xmlfile, "--running"}
	}); err != nil {
		return err
	}
	state, err := n.tool.run(ctx, virsh, "domstate", id)
	if err != nil || state != "running" {
		return errTarget
	}
	_, err = n.liveExternalSources(ctx, id, raw)
	return err
}
