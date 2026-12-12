package adapters

import (
	"context"
	"errors"
)

func (n NativeHardware) HardwareVersion(ctx context.Context, action, target string, args map[string]any) (string, error) {
	if action == hwPin && args["recreate"] == true {
		_, generation, err := n.pinnedReplacementPlan(ctx, target, args)
		return generation, err
	}
	switch action {
	case "hardware.drivers.rebuild":
		if target != "host" {
			return "", errTarget
		}
		return n.driverVersion()
	case "hardware.pci.vfio.update", "hardware.sriov.update":
		if action == "hardware.sriov.update" && args["vfio"] != nil {
			return n.vfVersion(ctx, target, args)
		}
		if action == pciVFIOAction && args["members"] != nil {
			return n.VFIOGroupVersion(ctx, target, args)
		}
		return n.PCIVersion(ctx, action, target, args)
	default:
		return n.PowerVersion(ctx, action, target, args)
	}
}
func (n NativeHardware) ChangeHardware(ctx context.Context, action, target string, args map[string]any) (map[string]any, error) {
	if err := authorize(ctx, action, target); err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	switch action {
	case "hardware.drivers.rebuild":
		if target != "host" {
			return nil, ErrNotApplied
		}
		return n.rebuildDrivers(ctx)
	case "hardware.pci.vfio.update", "hardware.sriov.update":
		if action == "hardware.sriov.update" && args["vfio"] != nil {
			return n.updateVF(ctx, target, args)
		}
		return n.UpdatePCI(ctx, action, target, args)
	default:
		return n.UpdatePower(ctx, action, target, args)
	}
}
func (n NativeHardware) VerifyHardwareBoot(ctx context.Context, action, target string, prior map[string]any) (map[string]any, bool, error) {
	switch action {
	case "hardware.pci.vfio.update":
		return n.VerifyVFIOBoot(ctx, target, prior)
	case "hardware.cpu.isolation.update":
		boot, bok := prior["boot_id"].(string)
		cpus, cok := prior["requested"].(string)
		if target != "host" || !bok || !cok {
			return nil, false, errTarget
		}
		return n.VerifyIsolationBoot(ctx, boot, cpus)
	default:
		return nil, false, errTarget
	}
}
