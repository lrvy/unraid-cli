//go:build consolematrix

package adapters

import (
	"context"
	"fmt"
	"slices"
)

// Fixture input for NativeVMs. Nothing here starts a process or connects to libvirt.
func ConsoleMatrixVM(uuid, xml string) NativeVMs {
	return NativeVMs{tool: func(ctx context.Context, path string, args ...string) (string, error) {
		if path == virsh {
			switch {
			case slices.Equal(args, []string{"domstate", uuid}):
				return "running", nil
			case slices.Equal(args, []string{"dumpxml", uuid}), slices.Equal(args, []string{"dumpxml", uuid, "--inactive", "--security-info"}):
				return xml, nil
			}
		}
		return "", fmt.Errorf("outside fixture: %q %q", path, args)
	}}
}
