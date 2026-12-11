//go:build !linux || !amd64

package adapters

import (
	"errors"
	"os"
)

func mountSearchRoot(*os.File, string) error {
	return errors.New("native search requires Linux amd64 mount descriptors")
}
func unmountSearchRoot(string) error {
	return errors.New("native search requires Linux amd64 mount descriptors")
}
