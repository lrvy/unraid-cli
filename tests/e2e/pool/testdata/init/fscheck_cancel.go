//go:build linux && amd64

package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// The default Btrfs check walks metadata. Empty files create real inode and
// directory items while leaving room for the hash-verified sample on vda1.
func seedFSCheckMetadata() error {
	root := filepath.Join(mountpoint, "cancel-metadata")
	if err := os.Mkdir(root, 0700); err != nil {
		return err
	}
	for d := range 80 {
		dir := filepath.Join(root, fmt.Sprintf("%02d", d))
		if err := os.Mkdir(dir, 0700); err != nil {
			return err
		}
		for i := range 256 {
			f, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("%03d", i)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		}
	}
	fmt.Println("FSCHECK_CANCEL_METADATA files=20480")
	return nil
}
