//go:build !linux

package adapters

import "context"

func (n NativeStorage) Usage(context.Context) (List[DiskUsage], error) {
	return List[DiskUsage]{Items: []DiskUsage{}}, errTarget
}
