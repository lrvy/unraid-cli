package adapters

import (
	"context"
	"encoding/xml"
	"strings"
	"time"
)

// libvirt stores managed-save images separately from the persistent definition.
// dominfo distinguishes an absent image from a failure to open an existing one.
func (n NativeVMs) managedImage(ctx context.Context, id string, want bool) (string, error) {
	info, e := n.tool.run(ctx, virsh, "dominfo", id)
	if e != nil {
		return "", e
	}
	fields := map[string]string{}
	for line := range strings.SplitSeq(info, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if ok {
			fields[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	if fields["UUID"] != id {
		return "", errTarget
	}
	if !want {
		if fields["Managed save"] != "no" {
			return "", errTarget
		}
		return "absent", nil
	}
	if fields["Managed save"] != "yes" {
		return "", errTarget
	}
	raw, e := n.tool.run(ctx, virsh, "managedsave-dumpxml", id)
	var image struct {
		XMLName xml.Name `xml:"domain"`
		UUID    string   `xml:"uuid"`
	}
	if e != nil || xml.Unmarshal([]byte(raw), &image) != nil || image.UUID != id {
		return "", errTarget
	}
	return hash(raw), nil
}

func (n NativeVMs) changeManagedPower(ctx context.Context, id, action string) (Reference, error) {
	command, want := "dompmwakeup", "running"
	if action == "vm.lifecycle.managed_save" {
		command, want = "managedsave", "shut off"
	}
	if action == "vm.lifecycle.managed_restore" {
		command = "start"
	}
	runner := n.tool
	if action == "vm.lifecycle.managed_save" || action == "vm.lifecycle.managed_restore" {
		runner = n.memoryTransferTool()
	}
	if _, e := runner.run(ctx, virsh, command, id); e != nil {
		return Reference{}, e
	}
	check, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		state, e := n.tool.run(check, virsh, "domstate", id)
		if e != nil {
			return Reference{}, e
		}
		if state == want {
			break
		}
		select {
		case <-check.Done():
			return Reference{}, check.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	v := map[string]string{"state": want}
	if command != "dompmwakeup" {
		present := command == "managedsave"
		image, e := n.managedImage(check, id, present)
		if e != nil {
			return Reference{}, e
		}
		v["managed_save"] = "no"
		if present {
			v["managed_save"] = "yes"
			v["image_digest"] = image
		}
	}
	return vmReceipt(id, v), nil
}
