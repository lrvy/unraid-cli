//go:build linux && amd64

// wipe-page reads or restores one page on the dedicated Unraid wipe-test disk.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	pageSize = 4096
	diskSize = 2 << 30

	// Linux x86-64 UAPI, <linux/fs.h>.
	blkGetDiskSeq = 0x80081280
	blkGetSize64  = 0x80081272
)

func ioctlUint64(fd, request uintptr) (uint64, error) {
	var value uint64
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, request, uintptr(unsafe.Pointer(&value)))
	if errno != 0 {
		return 0, errno
	}
	return value, nil
}

func verifyDisk(f *os.File, device string, sequence uint64) error {
	name := filepath.Base(device)
	if device != "/dev/"+name || name == "." || name == ".." {
		return errors.New("expected a direct kernel device path")
	}
	var held, current syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &held); err != nil {
		return err
	}
	if err := syscall.Lstat(device, &current); err != nil {
		return err
	}
	if held.Mode&syscall.S_IFMT != syscall.S_IFBLK || current.Mode&syscall.S_IFMT != syscall.S_IFBLK || held.Rdev != current.Rdev {
		return errors.New("descriptor and device path must identify the same block device")
	}
	seq, err := ioctlUint64(f.Fd(), blkGetDiskSeq)
	if err != nil {
		return fmt.Errorf("read descriptor disk sequence: %w", err)
	}
	size, err := ioctlUint64(f.Fd(), blkGetSize64)
	if err != nil {
		return fmt.Errorf("read descriptor capacity: %w", err)
	}
	if seq != sequence || size != diskSize {
		return errors.New("unexpected descriptor disk sequence or capacity")
	}
	serial, err := exec.Command("/bin/lsblk", "--nodeps", "--noheadings", "--output", "SERIAL", "--", device).Output()
	if err != nil {
		return fmt.Errorf("read disk serial: %w", err)
	}
	sysSeq, err := os.ReadFile(filepath.Join("/sys/class/block", name, "diskseq"))
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(serial)) != "CLIDATA2" || strings.TrimSpace(string(sysSeq)) != strconv.FormatUint(sequence, 10) {
		return errors.New("device path does not identify this generation of CLIDATA2")
	}
	return nil
}

func readPageFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != pageSize {
		return nil, errors.New("expected a regular 4096-byte page file")
	}
	page := make([]byte, pageSize)
	if _, err := io.ReadFull(f, page); err != nil {
		return nil, err
	}
	if !bytes.Equal(page, make([]byte, pageSize)) && !bytes.HasSuffix(page, []byte("SWAPSPACE2")) {
		return nil, errors.New("expected a zero page or swap signature")
	}
	return page, nil
}

func run(args []string) error {
	if len(args) != 4 || (args[0] != "read" && args[0] != "write") {
		return errors.New("usage: wipe-page read|write /dev/node expected-diskseq pagefile")
	}
	sequence, err := strconv.ParseUint(args[2], 10, 64)
	if err != nil || sequence == 0 {
		return errors.New("expected a positive disk sequence")
	}
	disk := os.NewFile(9, "inherited wipe fixture")
	if disk == nil {
		return errors.New("missing device descriptor 9")
	}
	defer disk.Close()
	if args[0] == "write" {
		page, err := readPageFile(args[3])
		if err != nil {
			return err
		}
		if err := verifyDisk(disk, args[1], sequence); err != nil {
			return err
		}
		if _, err := disk.WriteAt(page, 0); err != nil {
			return err
		}
		return disk.Sync()
	}
	if err := verifyDisk(disk, args[1], sequence); err != nil {
		return err
	}
	page := make([]byte, pageSize)
	if _, err := disk.ReadAt(page, 0); err != nil {
		return err
	}
	// Create only a new regular file. An existing block node, symlink, or
	// earlier recovery copy must never be opened for writing here.
	out, err := os.OpenFile(args[3], os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	if _, err := out.Write(page); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "wipe-page:", err)
		os.Exit(1)
	}
}
