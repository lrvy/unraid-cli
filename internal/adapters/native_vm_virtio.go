package adapters

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var virtioISOName = regexp.MustCompile(`^virtio-win-[0-9]+(\.[0-9]+){1,4}(-[0-9]+)?\.iso$`)

type driverISO struct {
	path, digest, generation string
	selected                 bool
}

func (n NativeVMs) driverImage(name string) (driverISO, error) {
	var d driverISO
	if !virtioISOName.MatchString(name) {
		return d, errTarget
	}
	path, stamp, e := n.mediaPath(map[string]any{"iso": name})
	if e != nil {
		return d, e
	}
	f, e := os.Open(n.vmPath(path))
	if e != nil {
		return d, e
	}
	defer f.Close()
	if !validDriverISO(f) {
		return d, errTarget
	}
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return d, e
	}
	again, now, e := n.mediaPath(map[string]any{"iso": name})
	if e != nil || again != path || stamp != now {
		return d, errTarget
	}
	data, e := regular(n.vmPath("/boot/config/domain.cfg"))
	if e != nil {
		return d, e
	}
	d.path, d.digest = path, hex.EncodeToString(h.Sum(nil))
	d.selected = parseINI(string(data))[""]["VIRTIOISO"] == path
	d.generation = hash(string(data) + "\x00" + stamp + "\x00" + d.digest)
	return d, nil
}
func (n NativeVMs) VirtIOInfo(ctx context.Context, name string) (Fields, error) {
	d, e := n.driverImage(name)
	if e != nil {
		// Distinguish an unpublished transfer from an existing malformed file.
		if !virtioISOName.MatchString(name) {
			return Fields{}, e
		}
		cfg, readErr := regular(n.vmPath("/boot/config/domain.cfg"))
		if readErr != nil {
			return Fields{}, e
		}
		dir := strings.TrimSuffix(parseINI(string(cfg))[""]["MEDIADIR"], "/")
		if !strings.HasPrefix(dir, "/mnt/") || filepath.Clean(dir) != dir {
			return Fields{}, e
		}
		real, x := filepath.EvalSymlinks(n.vmPath(dir))
		if x != nil || real != n.vmPath(dir) {
			return Fields{}, e
		}
		if _, x = os.Lstat(filepath.Join(real, name)); !errors.Is(x, os.ErrNotExist) {
			return Fields{}, e
		}
		id, nonce, x := driverOwner(n.vmPath("/run/unraid-cli-virtio/" + name + ".lock"))
		if x != nil {
			return Fields{}, x
		}
		v := map[string]string{"iso": name, "status": "absent"}
		if id != "" {
			v["status"] = "downloading"
			v["transfer_id"] = id
			v["bytes"] = "0"
			if st, x := os.Lstat(filepath.Join(real, ".unraid-virtio-"+nonce+".part")); x == nil && st.Mode().IsRegular() {
				v["bytes"] = strconv.FormatInt(st.Size(), 10)
			}
		}
		return Fields{Values: v}, nil
	}
	v := "no"
	if d.selected {
		v = "yes"
	}
	return Fields{Values: map[string]string{"iso": name, "sha256": d.digest, "selected": v, "status": "available"}}, nil
}
func (n NativeVMs) selectDriver(name, expected, generation string) (Reference, error) {
	d, e := n.driverImage(name)
	if e != nil || d.digest != expected || d.generation != generation {
		return Reference{}, ErrNotApplied
	}
	if _, e = saveConfig(n.vmPath("/boot/config/domain.cfg"), map[string]string{"VIRTIOISO": d.path}); e != nil {
		return Reference{}, e
	}
	after, e := n.driverImage(name)
	if e != nil || !after.selected || after.digest != expected {
		return Reference{}, errTarget
	}
	return vmReceipt(name, map[string]string{"selected": "yes", "sha256": after.digest, "iso": name}), nil
}

func validDriverISO(f *os.File) bool {
	// A boot volume descriptor may precede the primary volume descriptor.
	valid := false
	for block := 16; block < 80; block++ {
		var header [7]byte
		if _, e := f.ReadAt(header[:], int64(block*2048)); e != nil || !bytes.Equal(header[1:], []byte{'C', 'D', '0', '0', '1', 1}) || header[0] == 255 {
			break
		}
		if header[0] == 1 {
			valid = true
			break
		}
	}
	return valid
}

func (n NativeVMs) unusedDriver(ctx context.Context, name, want string) (driverISO, error) {
	d, e := n.driverImage(name)
	if e != nil || d.selected || d.digest != want {
		return d, errTarget
	}
	original, e := os.Stat(n.vmPath(d.path))
	if e != nil {
		return d, e
	}
	domains, e := n.Domains(ctx, "")
	if e != nil {
		return d, e
	}
	slices.Sort(domains.Items)
	var generation strings.Builder
	generation.WriteString(d.generation)
	for _, id := range domains.Items {
		state, e := n.tool.run(ctx, virsh, "domstate", id)
		if e != nil {
			return d, e
		}
		checks := [][]string{{"--inactive"}}
		if state != "shut off" {
			checks = append(checks, nil)
		}
		for _, flags := range checks {
			def, raw, e := n.readXML(ctx, id, flags...)
			if e != nil {
				return d, e
			}
			generation.WriteString(hash(raw))
			for _, device := range def.Disks {
				path := device.Source.File
				if path == "" {
					continue
				}
				// A user-share path and the underlying disk can have different inode
				// numbers on Unraid. Refuse even an ambiguous matching basename.
				if filepath.Base(path) == name {
					return d, errTarget
				}
				file, e := os.Stat(n.vmPath(path))
				if e != nil || os.SameFile(original, file) {
					return d, errTarget
				}
			}
		}
	}
	d.generation = hash(generation.String())
	return d, nil
}
func (n NativeVMs) removeDriver(ctx context.Context, name, want, expected string) (Reference, error) {
	d, e := n.unusedDriver(ctx, name, want)
	if e != nil || d.generation != expected {
		return Reference{}, ErrNotApplied
	}
	if e = os.Remove(n.vmPath(d.path)); e != nil {
		return Reference{}, e
	}
	if _, e = os.Lstat(n.vmPath(d.path)); !errors.Is(e, os.ErrNotExist) {
		return Reference{}, errTarget
	}
	return vmReceipt(name, map[string]string{"iso": name, "sha256": want, "status": "removed"}), nil
}
