package adapters

import (
	"errors"
	"fmt"
	"os"
	"path"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

func readShareLocation(user *os.Root, id string) (string, error) {
	f, err := user.Open(".")
	if err != nil {
		return "", err
	}
	defer f.Close()
	p, err := syscall.BytePtrFromString(fmt.Sprintf("/proc/self/fd/%d/%s", f.Fd(), id))
	if err != nil {
		return "", err
	}
	attr, _ := syscall.BytePtrFromString("system.LOCATION")
	var data [256]byte
	count, _, errno := syscall.Syscall6(syscall.SYS_LGETXATTR, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(attr)), uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 0, 0)
	runtime.KeepAlive(f)
	if errno != 0 {
		return "", errno
	}
	return strings.TrimSpace(string(data[:count])), nil
}

func verifyShareBacking(pool, share *os.Root, name, physical string) error {
	err := sameShareMount(pool, share)
	if !errors.Is(err, errShareMountBoundary) {
		return err
	}
	// A nested ZFS dataset or Btrfs subvolume may itself be mounted.
	// Only accept the matching child dataset/subvolume of this pinned pool,
	// never an unrelated bind mount at the same pathname.
	info, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	parent, err := mountInfoFor(pool, string(info))
	if err != nil {
		return err
	}
	child, err := mountInfoFor(share, string(info))
	if err != nil {
		return err
	}
	if child.target != physical || parent.fs != child.fs {
		return errTarget
	}
	switch child.fs {
	case "zfs":
		if child.root == "/" && child.source == parent.source+"/"+name {
			return nil
		}
	case "btrfs":
		if child.source == parent.source && child.root == path.Join(parent.root, name) {
			return nil
		}
	}
	return errTarget
}

type shareMountInfo struct{ root, target, fs, source string }

func mountInfoFor(dir *os.Root, data string) (shareMountInfo, error) {
	f, err := dir.Open(".")
	if err != nil {
		return shareMountInfo{}, err
	}
	defer f.Close()
	id, err := shareMountID(f)
	if err != nil {
		return shareMountInfo{}, err
	}
	wanted := strconv.FormatUint(id, 10)
	for line := range strings.SplitSeq(data, "\n") {
		header, options, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		fields := strings.Fields(header)
		fs := strings.Fields(options)
		if len(fields) > 5 && fields[0] == wanted && len(fs) >= 3 {
			return shareMountInfo{decodeMountName(fields[3]), decodeMountName(fields[4]), fs[0], decodeMountName(fs[1])}, nil
		}
	}
	return shareMountInfo{}, errTarget
}
