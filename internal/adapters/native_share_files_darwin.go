package adapters

import (
	"fmt"
	"os"
	"syscall"
)

func shareFileCTime(st *syscall.Stat_t) string { return fmt.Sprint(st.Ctimespec.Nano()) }

// Mac tests run on scratch files; Unraid's ACL and xattr backend is Linux.
func shareFileAttrs(src, dst *os.File) error { return nil }

func shareMountID(f *os.File) (uint64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return uint64(st.Sys().(*syscall.Stat_t).Dev), nil
}
