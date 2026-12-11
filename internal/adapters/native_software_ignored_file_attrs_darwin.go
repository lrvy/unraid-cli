package adapters

import "os"

// The native Unraid metadata implementation is exercised by the Linux tests.
func copyIgnoredAttrs(src, dst *os.File) error {
	return shareFileAttrs(src, dst)
}
