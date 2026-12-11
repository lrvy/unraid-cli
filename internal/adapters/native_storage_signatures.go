package adapters

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type blockObservation struct {
	Name     string             `json:"name"`
	Type     string             `json:"type"`
	DevNo    string             `json:"maj:min"`
	Mounts   []*string          `json:"mountpoints"`
	Children []blockObservation `json:"children"`
}

var blockNumber = regexp.MustCompile("^[0-9]+:[0-9]+$")

// Read signatures without erasing anything. Reject mounted partitions and
// holders (including dm-crypt, software RAID and LVM), not just a mounted
// whole disk. Never use a device name supplied directly by the caller.
func (n NativeStorage) deviceSignatures(ctx context.Context, device string) (int, string, error) {
	if !safe(device) {
		return 0, "", errTarget
	}
	root := "/dev/" + device
	raw, e := n.tool.run(ctx, "/bin/lsblk", "--json", "--paths", "--output", "NAME,TYPE,MAJ:MIN,MOUNTPOINTS", root)
	if e != nil {
		return 0, "", e
	}
	var tree struct {
		Nodes []blockObservation `json:"blockdevices"`
	}
	if json.Unmarshal([]byte(raw), &tree) != nil || len(tree.Nodes) != 1 || tree.Nodes[0].Name != root || tree.Nodes[0].Type != "disk" {
		return 0, "", errTarget
	}
	nodes := append([]blockObservation{tree.Nodes[0]}, tree.Nodes[0].Children...)
	seen := map[string]bool{}
	evidence := map[string]string{}
	count := 0
	for i, b := range nodes {
		if !blockNumber.MatchString(b.DevNo) || seen[b.DevNo] || b.Mounts == nil || !strings.HasPrefix(b.Name, "/dev/") || !safe(filepath.Base(b.Name)) || b.Name != "/dev/"+filepath.Base(b.Name) {
			return 0, "", errTarget
		}
		if i > 0 && (b.Type != "part" || len(b.Children) > 0) {
			return 0, "", errTarget
		}
		seen[b.DevNo] = true
		for _, p := range b.Mounts {
			if p != nil && *p != "" {
				return 0, "", errTarget
			}
		}
		s, e := n.tool.run(ctx, "/sbin/wipefs", "--no-act", "--json", "--output", "DEVICE,OFFSET,TYPE", b.Name)
		if e != nil {
			return 0, "", e
		}
		var report struct {
			Signatures *[]struct{ Device, Offset, Type string } `json:"signatures"`
		}
		if json.Unmarshal([]byte(s), &report) != nil || report.Signatures == nil {
			return 0, "", errTarget
		}
		for _, v := range *report.Signatures {
			if !slices.Contains([]string{b.Name, filepath.Base(b.Name)}, v.Device) || v.Offset == "" || v.Type == "" {
				return 0, "", errTarget
			}
		}
		count += len(*report.Signatures)
		evidence[b.DevNo] = b.Name + "\x00" + s
	}
	return count, storageDigest(evidence), nil
}
