package adapters

import (
	"context"
	"errors"
	"slices"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func pinRecreationTargets(in map[string]any) ([]string, error) {
	a, ok := catalog.Find("hardware.cpu.pinning", hwPin)
	if !ok || in["recreate"] != true {
		return nil, errTarget
	}
	keys, err := a.Targets(in)
	if err != nil || len(keys) != 2 {
		return nil, errTarget
	}
	return keys, nil
}

func (n NativeHardware) pinnedReplacementPlan(ctx context.Context, key string, in map[string]any) (powerOperation, string, error) {
	keys, err := pinRecreationTargets(in)
	if err != nil || !slices.Contains(keys, key) {
		return powerOperation{}, "", errTarget
	}
	op, err := n.preparePinRecreation(ctx, keys[0], in["template"].(string))
	if err != nil {
		return powerOperation{}, "", err
	}
	boot, err := file(n.hwPath("/proc/sys/kernel/random/boot_id"))
	if err != nil || boot == "" {
		return powerOperation{}, "", errTarget
	}
	return op, storageDigest([]any{hwPin, keys, boot, op.state}), nil
}

func (n NativeHardware) RecreatePinnedContainer(ctx context.Context, in map[string]any, expected string) (map[string]any, error) {
	keys, err := pinRecreationTargets(in)
	if err != nil || authorize(ctx, hwPin, keys...) != nil || expected == "" {
		return nil, ErrNotApplied
	}
	op, version, err := n.pinnedReplacementPlan(ctx, keys[0], in)
	if err != nil || version != expected {
		return nil, errors.Join(ErrNotApplied, err)
	}
	return op.apply(ctx)
}

func (f FakeHardware) fakeReplacementGeneration(keys []string) string {
	for _, key := range keys {
		if f.Versions[key] == "" {
			return ""
		}
	}
	return storageDigest([]string{f.Versions["host"], keys[0], f.Versions[keys[0]], keys[1], f.Versions[keys[1]]})
}
func (f FakeHardware) RecreatePinnedContainer(ctx context.Context, in map[string]any, expected string) (map[string]any, error) {
	keys, err := pinRecreationTargets(in)
	if err != nil || authorize(ctx, hwPin, keys...) != nil || expected == "" {
		return nil, ErrNotApplied
	}
	defer f.locked(hwPin)()
	if v := f.fakeReplacementGeneration(keys); v == "" || v != expected || f.Fail[keys[0]] {
		return nil, ErrNotApplied
	}
	oldID := keys[0]
	newID := hash(oldID + ":" + expected)
	f.Versions[newID] = hash(expected + newID)
	delete(f.Versions, oldID)
	f.Versions[keys[1]] = hash("cleared:" + expected)
	return map[string]any{"target": oldID, "old_id": oldID, "new_id": newID, "template_managed": true, "saved": "", "live": "", "effective_cpus": "0-1", "inherited": true, "mounts_digest": hash("volumes"), "siblings_digest": hash("siblings"), "template_digest": f.Versions[keys[1]]}, nil
}
