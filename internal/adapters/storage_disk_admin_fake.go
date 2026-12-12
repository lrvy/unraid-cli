package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func (f FakeStorage) DiskAdminVersion(ctx context.Context, action, key string, in map[string]any) (string, error) {
	defer f.locked("version")()
	if f.Versions[key] == "" {
		return "", errTarget
	}
	if action == smartStart || action == smartAbort {
		if (f.Tasks["smart:"+key] == "running") != (action == smartAbort) {
			return "", errTarget
		}
	}
	return f.diskAdminGeneration(action, key), nil
}
func (f FakeStorage) diskAdminGeneration(action, key string) string {
	return storageDigest([]any{f.Versions[key], f.Tasks["smart:"+key], f.Tasks[action+":"+key]})
}
func (f FakeStorage) ChangeDiskAdmin(ctx context.Context, action, key string, in map[string]any, expected ...string) (Reference, error) {
	keys := []string{key}
	if action == perDiskSettings {
		target, _ := in["target"].(string)
		scope, err := diskSettingsKeys(in)
		if err != nil || key != "disk:"+target {
			return Reference{}, ErrNotApplied
		}
		keys = scope
	}
	if err := authorize(ctx, action, keys...); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer f.locked(action)()
	if f.Versions[key] == "" || f.Fail[key] || len(expected) > 0 && (len(expected) != 1 || expected[0] != f.diskAdminGeneration(action, key)) {
		return Reference{}, ErrNotApplied
	}
	val := map[string]string{}
	for k, v := range in {
		if k != "target" && k != "pool" && k != "members" {
			s, ok := v.(string)
			if !ok {
				return Reference{}, ErrNotApplied
			}
			val[k] = s
		}
	}
	if action == smartStart || action == smartAbort {
		if (f.Tasks["smart:"+key] == "running") != (action == smartAbort) {
			return Reference{}, ErrNotApplied
		}
		state := "running"
		if action == smartAbort {
			state = "aborted"
		}
		f.Tasks["smart:"+key] = state
		val["state"] = state
		val["disk_id"] = strings.TrimPrefix(key, "disk:")
	}
	raw, err := json.Marshal(val)
	if err != nil {
		return Reference{}, err
	}
	f.Tasks[action+":"+key] = string(raw)
	return Reference{Ref: hash(string(raw)), Values: val}, nil
}
func (f FakeStorage) ScheduleVersion(ctx context.Context, action string, in map[string]any) (string, error) {
	if _, err := catalog.StorageScheduleForm(action, in); err != nil {
		return "", err
	}
	defer f.locked("version")()
	return storageDigest([]string{f.Versions["host"], f.Tasks[action]}), nil
}
func (f FakeStorage) UpdateSchedule(ctx context.Context, action string, in map[string]any, expected ...string) (Reference, error) {
	if err := authorize(ctx, action, "host"); err != nil {
		return Reference{}, err
	}
	form, err := catalog.StorageScheduleForm(action, in)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer f.locked(action)()
	if f.Fail["host"] || len(expected) > 0 && (len(expected) != 1 || expected[0] != storageDigest([]string{f.Versions["host"], f.Tasks[action]})) {
		return Reference{}, ErrNotApplied
	}
	raw, _ := json.Marshal(form)
	f.Tasks[action] = string(raw)
	return Reference{Ref: hash(f.Tasks[action]), Values: form}, nil
}
func (f FakeStorage) TrimVersion(ctx context.Context, pool string) (string, error) {
	return f.Version(ctx, "pool:"+pool)
}
func (f FakeStorage) StartTrim(ctx context.Context, pool, stateDir, runID, expected string) (Reference, error) {
	if err := authorize(ctx, trimAction, "pool:"+pool); err != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.locked(trimAction)()
	v := f.Versions["pool:"+pool]
	if v == "" || v != expected {
		return Reference{}, ErrNotApplied
	}
	f.Tasks["trim:"+runID] = v
	return Reference{Ref: runID, Values: map[string]string{"pool": pool}}, nil
}
func (f FakeStorage) ObserveTrim(ctx context.Context, pool, stateDir, runID string) (string, Reference, error) {
	if err := authorize(ctx, trimAction, "pool:"+pool); err != nil {
		return "unknown", Reference{}, err
	}
	defer f.locked("observeTrim")()
	ref := Reference{Ref: runID, Values: map[string]string{"pool": pool}}
	if v := f.Tasks["trim:"+runID]; v == "" || v != f.Versions["pool:"+pool] {
		return "unknown", ref, nil
	}
	if bytes := f.Tasks["trim.done:"+runID]; bytes != "" {
		ref.Values["bytes_trimmed"] = bytes
		return "succeeded", ref, nil
	}
	return "running", ref, nil
}
