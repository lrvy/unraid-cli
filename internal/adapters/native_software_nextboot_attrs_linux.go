package adapters

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
)

// Compare extended attributes on both sides of a queue exchange. POSIX ACLs
// and user attributes are copied by shareFileAttrs on pinned descriptors.
func nextbootAttrDigest(f *os.File) (string, error) {
	path := fmt.Sprintf("/proc/self/fd/%d", f.Fd())
	buf := make([]byte, 65536)
	n, err := syscall.Listxattr(path, buf)
	if errors.Is(err, syscall.ENOTSUP) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	names := strings.FieldsFunc(string(buf[:n]), func(r rune) bool { return r == 0 })
	if len(names) == 0 {
		return "", nil
	}
	slices.Sort(names)
	h := sha256.New()
	for _, name := range names {
		n, err = syscall.Getxattr(path, name, buf)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%q %d\n", name, n)
		h.Write(buf[:n])
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
