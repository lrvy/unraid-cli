package adapters

import "context"

func (f FakeStorage) fsCheckGeneration(action, id, mode string) (string, error) {
	key := "disk:" + id
	if f.Versions[key] == "" || f.ArrayState["startMode"] != "Maintenance" || f.ArrayState["mdState"] != "STARTED" {
		return "", errTarget
	}
	active := f.Tasks["fscheck:"+id]
	if (active != "") != (action == fsCheckCancel) {
		return "", errTarget
	}
	return storageDigest([]string{f.Versions[key], action, mode, active}), nil
}
func (f FakeStorage) FSCheckVersion(ctx context.Context, action, id, mode string) (string, error) {
	if authorize(ctx, action, "disk:"+id) != nil {
		return "", errTarget
	}
	defer f.locked("version")()
	return f.fsCheckGeneration(action, id, mode)
}
func (f FakeStorage) ChangeFSCheck(ctx context.Context, action, id, mode, state, run, expected string) (string, Reference, error) {
	if authorize(ctx, action, "disk:"+id) != nil {
		return "failed", Reference{}, ErrNotApplied
	}
	defer f.locked(action)()
	v, e := f.fsCheckGeneration(action, id, mode)
	if e != nil || v != expected {
		return "failed", Reference{}, ErrNotApplied
	}
	ref := Reference{Ref: run, Values: map[string]string{"disk_id": id, "state": "running"}}
	key := "fscheck:" + id
	if action == fsCheckCancel {
		f.Tasks["fscheck-result:"+f.Tasks[key]] = "failed"
		delete(f.Tasks, key)
		ref.Values["state"] = "cancelled"
		return "succeeded", ref, nil
	}
	f.Tasks[key] = run
	f.Tasks["fscheck-disk:"+run] = id
	f.Tasks["fscheck-result:"+run] = "running"
	return "running", ref, nil
}
func (f FakeStorage) ObserveFSCheck(ctx context.Context, state, run string) (string, Reference, error) {
	defer f.locked("observeFSCheck")()
	id := f.Tasks["fscheck-disk:"+run]
	if id == "" || authorize(ctx, fsCheckStart, "disk:"+id) != nil {
		return "unknown", Reference{}, errTarget
	}
	status := f.Tasks["fscheck-result:"+run]
	return status, Reference{Ref: run, Values: map[string]string{"disk_id": id, "state": status}}, nil
}
