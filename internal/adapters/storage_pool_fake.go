package adapters

import (
	"context"
	"strings"
)

type fakePoolJob struct{ action, id, pool, operation string }

func (f FakeStorage) poolVersion(action, id, pool, operation string) (string, error) {
	job, err := poolJobFor(action, operation)
	if err != nil {
		return "", err
	}
	keys := poolKeys(id, pool)
	if len(keys) == 0 {
		return "", errTarget
	}
	parts := []string{action, operation}
	for _, k := range keys {
		if f.Versions[k] == "" {
			return "", errTarget
		}
		parts = append(parts, k, f.Versions[k])
	}
	selected := id
	if selected == "" {
		selected = pool
	}
	current := f.Tasks[selected]
	if job.Verb == "start" && current != "" || job.Verb == "stop" && current == "" {
		return "", errTarget
	}
	if task, ok := f.poolJobs[current]; ok && job.Verb == "stop" && task.operation != job.Operation {
		return "", errTarget
	}
	return storageDigest(append(parts, current)), nil
}
func (f FakeStorage) PoolVersion(ctx context.Context, action, id, pool, operation string) (string, error) {
	if e := authorize(ctx, action, poolKeys(id, pool)...); e != nil {
		return "", e
	}
	defer f.locked("version")()
	return f.poolVersion(action, id, pool, operation)
}
func (f FakeStorage) PoolStatus(ctx context.Context, action, id, pool, op string) (Fields, error) {
	if e := authorize(ctx, action, poolKeys(id, pool)...); e != nil {
		return Fields{}, e
	}
	defer f.locked("poolStatus")()
	if _, e := f.poolVersion(action, id, pool, op); e != nil {
		return Fields{}, e
	}
	key := id
	if key == "" {
		key = pool
	}
	state := "idle"
	if task, ok := f.poolJobs[f.Tasks[key]]; ok && task.operation == op {
		state = "running"
	}
	return Fields{map[string]string{"state": state, "operation": op}}, nil
}
func (f FakeStorage) ChangePool(ctx context.Context, action, id, pool, operation, dir, runID, expected string) (string, Reference, error) {
	if e := authorize(ctx, action, poolKeys(id, pool)...); e != nil {
		return "failed", Reference{}, ErrNotApplied
	}
	defer f.locked("maintenance")()
	v, e := f.poolVersion(action, id, pool, operation)
	if e != nil || v != expected {
		return "failed", Reference{}, ErrNotApplied
	}
	for _, k := range poolKeys(id, pool) {
		if f.Fail[k] {
			return "failed", Reference{}, ErrNotApplied
		}
	}
	key := id
	if key == "" {
		key = pool
	}
	switch {
	case strings.HasSuffix(action, ".start"):
		if f.Tasks[key] != "" {
			return "failed", Reference{}, ErrNotApplied
		}
		if f.poolJobs == nil {
			f.poolJobs = map[string]fakePoolJob{}
		}
		job, _ := poolJobFor(action, operation)
		f.poolJobs[runID] = fakePoolJob{action, id, pool, job.Operation}
		f.Tasks[key] = runID
		return "running", Reference{Ref: runID, Values: map[string]string{"state": "running"}}, nil
	case strings.HasSuffix(action, ".cancel") || strings.HasSuffix(action, ".stop"):
		if f.Tasks[key] == "" {
			return "failed", Reference{}, ErrNotApplied
		}
		f.Tasks[f.Tasks[key]] = "failed"
		delete(f.Tasks, key)
	case !strings.HasSuffix(action, ".upgrade"):
		return "failed", Reference{}, ErrNotApplied
	}
	return "succeeded", Reference{Ref: runID, Values: map[string]string{"state": "confirmed"}}, nil
}
func (f FakeStorage) ObservePool(ctx context.Context, state, runID string) (string, Reference, error) {
	defer f.locked("observePool")()
	job, ok := f.poolJobs[runID]
	if !ok || authorize(ctx, job.action, poolKeys(job.id, job.pool)...) != nil {
		return "unknown", Reference{}, errTarget
	}
	key := job.id
	if key == "" {
		key = job.pool
	}
	status := f.Tasks[runID]
	if status == "" && f.Tasks[key] == runID {
		status = "running"
	}
	switch status {
	case "running", "failed", "succeeded":
	default:
		status = "unknown"
	}
	return status, Reference{Ref: runID, Values: map[string]string{"state": status}}, nil
}

func (f FakeStorage) poolScheduleVersion(action, pool string, req PoolSchedule) (string, error) {
	if _, e := poolScheduleFor(action, pool, req); e != nil {
		return "", e
	}
	v := f.Versions["pool:"+pool]
	if v == "" {
		return "", errTarget
	}
	return storageDigest([]any{action, pool, req, v, f.Tasks[action+":"+pool]}), nil
}
func (f FakeStorage) PoolScheduleVersion(ctx context.Context, action, pool string, req PoolSchedule) (string, error) {
	if e := authorize(ctx, action, "pool:"+pool); e != nil {
		return "", e
	}
	defer f.locked("version")()
	return f.poolScheduleVersion(action, pool, req)
}
func (f FakeStorage) SetPoolSchedule(ctx context.Context, action, pool, expected string, req PoolSchedule) (Reference, error) {
	if e := authorize(ctx, action, "pool:"+pool); e != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.locked("poolSchedule")()
	v, e := f.poolScheduleVersion(action, pool, req)
	if e != nil || v != expected || f.Fail["pool:"+pool] {
		return Reference{}, ErrNotApplied
	}
	spec, _ := poolScheduleFor(action, pool, req)
	spec.form["pool"] = pool
	f.Tasks[action+":"+pool] = storageDigest(spec.form)
	return Reference{Ref: f.Tasks[action+":"+pool], Values: spec.form}, nil
}
