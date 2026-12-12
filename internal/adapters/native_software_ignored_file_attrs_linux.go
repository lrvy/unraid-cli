package adapters

import (
	"os"
)

// Preserve regular-file ACLs and user metadata. Unhandled namespaces must
// never disappear silently when a new ignored.json inode is published.
func copyIgnoredAttrs(src, dst *os.File) error {
	want, err := nextbootAttrDigest(src)
	if err != nil {
		return err
	}
	if err := shareFileAttrs(src, dst); err != nil {
		return err
	}
	got, err := nextbootAttrDigest(dst)
	if err != nil {
		return err
	}
	if got != want {
		return errTarget
	}
	return nil
}
