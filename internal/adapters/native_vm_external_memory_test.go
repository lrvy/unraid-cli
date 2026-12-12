package adapters

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestVMExternalMemoryObservesSavedUUID(t *testing.T) {
	f := newCheckpointFixture(t, "")
	state := "running"
	refuseCapture := true
	var saved string
	f.n.tool = func(ctx context.Context, path string, a ...string) (string, error) {
		switch a[0] {
		case "domstate":
			return state, nil
		case "dumpxml":
			raw, e := f.tool(ctx, path, a...)
			if !slices.Contains(a, "--inactive") && state == "running" {
				raw = strings.Replace(raw, "<domain ", "<domain id='17' ", 1)
			}
			return raw, e
		case "snapshot-create-as":
			if len(a) < 9 || a[5] != "--live" || a[6] != "--memspec" || a[7] != filepath.Join(f.dir, "memoryLive.mem")+",snapshot=external" {
				return "", errTarget
			}
			if refuseCapture {
				return "", errTarget
			}
			vmWriteFile(t, f.n, filepath.Join(f.dir, "memoryLive.mem"), "save image")
			saved = f.xml
			diskArgs := append(slices.Clone(a[:5]), "--disk-only")
			return f.tool(ctx, path, append(diskArgs, a[8:]...)...)
		case "snapshot-dumpxml":
			raw, e := f.tool(ctx, path, a...)
			return strings.Replace(raw, "<state>shutoff</state>", "<state>running</state>", 1), e
		case "save-image-dumpxml":
			return saved, nil
		}
		return f.tool(ctx, path, a...)
	}
	if _, e := f.call("create", "Live", nil); e == nil {
		t.Fatal("running snapshot without explicit mode")
	}
	if _, err := f.call("create", "Live", map[string]any{"memory": true}); err == nil {
		t.Fatal("rejected native capture reported success")
	}
	if _, err := os.Lstat(f.n.vmPath(filepath.Join(f.dir, "Live.running"))); !os.IsNotExist(err) {
		t.Fatal("unused sidecar retained after a rejected native call", err)
	}
	refuseCapture = false
	r, e := f.call("create", "Live", map[string]any{"memory": true})
	if e != nil || r.Values["memory"] != "true" || r.Values["domain_state"] != "running" {
		t.Fatal(r, e)
	}
	state = "shut off"
	in := map[string]any{"target": testDomain, "name": "Live", "drives": []any{"vda", "vdb"}, "branch": "Restored", "memory": true, "confirm": true}
	const action = "vm.external_snapshot.revert"
	if _, e := f.n.prepareExternal(t.Context(), action, testDomain, in); e != nil {
		t.Fatal(e)
	}
	// The unextended stock format contains the native save image and XML
	// under this domain's UUID, and records no Agent-specific generations.
	db, rows, original, err := f.n.externalDB("test")
	if err != nil {
		t.Fatal(err)
	}
	var legacy externalRecord
	if err := json.Unmarshal(rows["Live"], &legacy); err != nil {
		t.Fatal(err)
	}
	captured := time.Now().Add(-time.Minute).Truncate(time.Second)
	legacy.UUID, legacy.MemoryIdentity, legacy.ParentIdentities = "", "", nil
	legacy.Created = strconv.FormatInt(captured.Unix(), 10)
	rows["Live"], _ = json.Marshal(legacy)
	raw, _ := json.Marshal(rows)
	if err = os.WriteFile(db, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = f.n.prepareExternal(t.Context(), action, testDomain, in); err == nil {
		t.Fatal("stock restore accepted a parent written after capture")
	}
	times := map[string]time.Time{}
	for _, path := range f.base {
		path = f.n.vmPath(path)
		stat, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		times[path] = stat.ModTime()
		before := captured.Add(-time.Minute)
		if err = os.Chtimes(path, before, before); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = f.n.prepareExternal(t.Context(), action, testDomain, in); err != nil {
		t.Fatal("stock checkpoint with verified disk parents and RAM", err)
	}
	for path, previous := range times {
		if err = os.Chtimes(path, previous, previous); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(db, original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = f.n.prepareExternal(t.Context(), action, testDomain, in); err != nil {
		t.Fatal("fixture was not restored", err)
	}
	saved = strings.Replace(saved, testDomain, otherDomain, 1)
	if _, e := f.n.prepareExternal(t.Context(), action, testDomain, in); e == nil {
		t.Fatal("foreign saved domain accepted")
	}
	saved = strings.Replace(saved, otherDomain, testDomain, 1)
	if e = os.WriteFile(f.n.vmPath(filepath.Join(f.dir, "memoryLive.mem")), []byte("replaced"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := f.n.prepareExternal(t.Context(), action, testDomain, in); e == nil {
		t.Fatal("changed save image accepted")
	}
}
