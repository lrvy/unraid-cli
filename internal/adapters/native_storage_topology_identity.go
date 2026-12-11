package adapters

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Cross-check emhttp's mutable kernel name against the current kernel/udev
// identity. diskseq changes when a kernel block device is reprobed or reused.
func (n NativeStorage) physicalGeneration(id, device string) (string, error) {
	if !safe(id) || !safe(device) {
		return "", errTarget
	}
	base := n.adminPath("/sys/class/block/" + device)
	if _, e := os.Lstat(filepath.Join(base, "partition")); !errors.Is(e, os.ErrNotExist) {
		return "", errTarget
	}
	devno, e := file(filepath.Join(base, "dev"))
	if e != nil || !blockNumber.MatchString(devno) {
		return "", errTarget
	}
	seq, e := file(filepath.Join(base, "diskseq"))
	if e != nil || seq == "" {
		return "", errTarget
	}
	b, e := os.ReadFile(n.adminPath("/run/udev/data/b" + devno))
	if e != nil {
		return "", e
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "E:ID_SERIAL=") || strings.HasPrefix(line, "E:ID_WWN=") || strings.HasPrefix(line, "E:ID_SCSI_SERIAL=") {
			_, value, _ := strings.Cut(line, "=")
			if value == id {
				return storageDigest([]string{devno, seq, id}), nil
			}
		}
		if path, ok := strings.CutPrefix(line, "S:disk/by-id/"); ok {
			prefix, value, ok := strings.Cut(path, "-")
			if ok && (prefix == "ata" || prefix == "nvme" || prefix == "scsi" || prefix == "virtio" || prefix == "usb" || prefix == "wwn") && value == id {
				return storageDigest([]string{devno, seq, id}), nil
			}
		}
	}
	return "", errTarget
}
