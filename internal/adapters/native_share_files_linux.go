package adapters

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

func shareFileCTime(st *syscall.Stat_t) string { return fmt.Sprint(st.Ctim.Nano()) }

// Use pinned descriptors for both metadata endpoints. An unexpected security
// attribute cannot be carried onto user-supplied bytes. Fail before publication.
func shareLocationAttr(name string) bool {
	return name == "system.LOCATION" || name == "system.LOCATIONS"
}

func shareFileAttrs(src, dst *os.File) error {
	from := fmt.Sprintf("/proc/self/fd/%d", src.Fd())
	to := fmt.Sprintf("/proc/self/fd/%d", dst.Fd())
	names := make([]byte, 65536)
	n, err := syscall.Listxattr(from, names)
	if errors.Is(err, syscall.ENOTSUP) {
		return nil
	}
	if err != nil {
		return err
	}
	attrs := strings.FieldsFunc(string(names[:n]), func(r rune) bool { return r == 0 })
	for _, attr := range attrs {
		if shareLocationAttr(attr) {
			continue
		}
		if !strings.HasPrefix(attr, "user.") && attr != "system.posix_acl_access" && attr != "system.posix_acl_default" {
			return errTarget
		}
		value := make([]byte, 65536)
		n, err := syscall.Getxattr(from, attr, value)
		if err != nil {
			return err
		}
		if err = syscall.Setxattr(to, attr, value[:n], 0); err != nil {
			return err
		}
	}
	// A destination with a default ACL may have added an access ACL.
	n, err = syscall.Listxattr(to, names)
	if errors.Is(err, syscall.ENOTSUP) && len(attrs) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	for _, attr := range strings.FieldsFunc(string(names[:n]), func(r rune) bool { return r == 0 }) {
		if !shareLocationAttr(attr) && !slices.Contains(attrs, attr) {
			if attr != "system.posix_acl_access" && attr != "system.posix_acl_default" && !strings.HasPrefix(attr, "user.") {
				return errTarget
			}
			if err = syscall.Removexattr(to, attr); err != nil {
				return err
			}
		}
	}
	return nil
}

func shareMountID(f *os.File) (uint64, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", f.Fd()))
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if id, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			return strconv.ParseUint(strings.TrimSpace(id), 10, 64)
		}
	}
	return 0, errTarget
}
