package adapters

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

const testDomain = "16a6a30a-aaae-4573-bdf6-f9ff328c7c7d"
const otherDomain = "16a6a30a-aaae-4573-bdf6-f9ff328c7c7e"
const snapName = "before update"

func vmReply(output string, args ...string) toolReply {
	return toolReply{argv: append([]string{virsh}, args...), reply: output}
}

func snapshotXML(id, name, state string) string {
	return "<domainsnapshot><name>" + name + "</name><state>" + state + "</state><creationTime>17341</creationTime><domain><uuid>" + id + "</uuid></domain></domainsnapshot>"
}

func TestVMSnapshotNativeAuthorization(t *testing.T) {
	n := NativeVMs{tool: mockTool(t)}
	for _, test := range []struct {
		action string
		call   func(context.Context, string, string) (Reference, error)
	}{{"vm.snapshot.delete", n.DeleteSnapshot}, {"vm.snapshot.revert", n.RevertSnapshot}} {
		for _, scope := range []string{"vm:" + testDomain, catalog.SnapshotKey(testDomain, "other"), catalog.SnapshotKey(otherDomain, snapName)} {
			if _, e := test.call(WithGrant(t.Context(), test.action, []string{scope}), testDomain, snapName); e == nil {
				t.Fatalf("accepted %s", scope)
			}
		}
		ctx := WithGrant(t.Context(), "vm.snapshot.create", []string{catalog.SnapshotKey(testDomain, snapName)})
		if _, e := test.call(ctx, testDomain, snapName); e == nil {
			t.Fatal("accepted different action")
		}
		for _, name := range []string{"--children", "../sibling", "other\nname"} {
			if _, e := test.call(WithGrant(t.Context(), test.action, []string{catalog.SnapshotKey(testDomain, name)}), testDomain, name); e == nil {
				t.Fatalf("accepted %q", name)
			}
		}
	}
	if _, e := n.ListSnapshots(t.Context(), "--help"); e == nil {
		t.Fatal("accepted option as UUID")
	}
}

func TestVMSnapshotListExactNames(t *testing.T) {
	n := NativeVMs{tool: mockTool(t, vmReply("UUID: "+testDomain, "dominfo", testDomain), vmReply(" first\nbefore update\nlast \n\n", "snapshot-list", testDomain, "--name"))}
	list, e := n.ListSnapshots(t.Context(), testDomain)
	if e != nil || !slices.Equal(list.Items, []string{" first", "before update", "last "}) {
		t.Fatalf("list = %q, %v", list.Items, e)
	}
}

func TestVMRevertRequiresMatchingDefinitionAndState(t *testing.T) {
	for _, tc := range []struct {
		name, state, definition, current, observed string
		ok                                         bool
	}{
		{"active", "running", "", "", "running", true},
		{"disk only", "disk-snapshot", "", "", "shut off", true},
		{"paused", "paused", "", "", "paused", true},
		{"wrong readback", "running", "", "", "shut off", false},
		{"wrong definition owner", "running", snapshotXML(otherDomain, snapName, "running"), "", "", false},
		{"wrong definition name", "running", snapshotXML(testDomain, "sibling", "running"), "", "", false},
		{"invalid definition", "running", "<name/>", "", "", false},
		{"wrong current", "running", "", snapshotXML(testDomain, "sibling", "running"), "", false},
		{"replaced snapshot", "running", "", strings.Replace(snapshotXML(testDomain, snapName, "running"), "17341", "17342", 1), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def := snapshotXML(testDomain, snapName, tc.state)
			if tc.definition != "" {
				def = tc.definition
			}
			calls := []toolReply{vmReply("UUID: "+testDomain, "dominfo", testDomain), vmReply(def, "snapshot-dumpxml", testDomain, snapName)}
			if tc.definition == "" {
				current := def
				if tc.current != "" {
					current = tc.current
				}
				calls = append(calls, vmReply("Reverted", "snapshot-revert", testDomain, snapName), vmReply(current, "snapshot-current", testDomain))
				if tc.current == "" {
					calls = append(calls, vmReply(tc.observed, "domstate", testDomain))
				}
			}
			n := NativeVMs{tool: mockTool(t, calls...)}
			ref, e := n.RevertSnapshot(WithGrant(t.Context(), "vm.snapshot.revert", []string{catalog.SnapshotKey(testDomain, snapName)}), testDomain, snapName)
			if (e == nil) != tc.ok || (tc.ok && (ref.Ref != snapName || ref.VMState != tc.observed)) {
				t.Fatalf("revert = %+v, %v", ref, e)
			}
			if !tc.ok && tc.definition == "" && errors.Is(e, ErrNotApplied) {
				t.Fatal("cannot rule out a change after dispatch")
			}
		})
	}
}

func TestVMDeleteRequiresAllOtherSnapshotsPreserved(t *testing.T) {
	for _, tc := range []struct {
		name, after string
		readErr     error
		ok          bool
	}{
		{"only selected removed", "newer\nbase", nil, true},
		{"target still exists", "base\nbefore update\nnewer", nil, false},
		{"sibling missing", "base", nil, false},
		{"list failed", "", errors.New("disconnected"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := vmReply(tc.after, "snapshot-list", testDomain, "--name")
			last.err = tc.readErr
			n := NativeVMs{tool: mockTool(t, vmReply("UUID: "+testDomain, "dominfo", testDomain), vmReply(snapshotXML(testDomain, snapName, "shutoff"), "snapshot-dumpxml", testDomain, snapName), vmReply("base\nbefore update\nnewer", "snapshot-list", testDomain, "--name"), vmReply("deleted", "snapshot-delete", testDomain, snapName), last)}
			ref, e := n.DeleteSnapshot(WithGrant(t.Context(), "vm.snapshot.delete", []string{catalog.SnapshotKey(testDomain, snapName)}), testDomain, snapName)
			if (e == nil) != tc.ok || tc.ok && ref.Ref != snapName || errors.Is(e, ErrNotApplied) {
				t.Fatalf("delete = %+v, %v", ref, e)
			}
		})
	}
}

func TestVMSavedSnapshotGeneration(t *testing.T) {
	var calls []toolReply
	for _, created := range []string{"111", "222"} {
		def := strings.Replace(snapshotXML(testDomain, snapName, "shutoff"), "17341", created, 1)
		calls = append(calls, vmReply("UUID: "+testDomain, "dominfo", testDomain), vmReply("<domain><uuid>"+testDomain+"</uuid></domain>", "dumpxml", testDomain), vmReply("shut off", "domstate", testDomain), vmReply(def, "snapshot-dumpxml", testDomain, snapName))
	}
	n := NativeVMs{tool: mockTool(t, calls...)}
	key := catalog.SnapshotKey(testDomain, snapName)
	before, e := n.SnapshotVersion(t.Context(), key)
	if e != nil {
		t.Fatal(e)
	}
	after, e := n.SnapshotVersion(t.Context(), key)
	if e != nil || after == before {
		t.Fatal("same-name replacement retained old version")
	}
}

func TestVMLifecycleCommands(t *testing.T) {
	for _, tc := range []struct{ op, cmd, state string }{{"start", "start", "running"}, {"pause", "suspend", "paused"}, {"resume", "resume", "running"}, {"force_stop", "destroy", "shut off"}, {"stop", "shutdown", "shut off"}} {
		t.Run(tc.op, func(t *testing.T) {
			args := []toolReply{vmReply("UUID: "+testDomain, "dominfo", testDomain), vmReply("accepted", tc.cmd, testDomain)}
			if tc.op == "stop" {
				args = append(args, vmReply("running", "domstate", testDomain))
			}
			args = append(args, vmReply(tc.state, "domstate", testDomain))
			n := NativeVMs{tool: mockTool(t, args...)}
			if _, e := n.Lifecycle(WithGrant(t.Context(), "vm.lifecycle."+tc.op, []string{"vm:" + otherDomain}), testDomain, tc.op); e == nil {
				t.Fatal("accepted other domain grant")
			}
			r, e := n.Lifecycle(WithGrant(t.Context(), "vm.lifecycle."+tc.op, []string{"vm:" + testDomain}), testDomain, tc.op)
			if e != nil || r.Ref != testDomain+":"+tc.state {
				t.Fatalf("lifecycle = %+v, %v", r, e)
			}
		})
	}
	n := NativeVMs{tool: mockTool(t)}
	if _, e := n.Lifecycle(WithGrant(t.Context(), "vm.lifecycle.destroy", []string{"vm:" + testDomain}), testDomain, "destroy"); e == nil {
		t.Fatal("accepted unregistered operation")
	}
}

func TestVMAutostartNativeReadback(t *testing.T) {
	for _, tc := range []struct {
		name, report string
		enabled, ok  bool
	}{
		{"enabled", "enable", true, true}, {"disabled", "disable", false, true}, {"unchanged", "disable", true, false}, {"missing field", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"autostart", testDomain}
			if !tc.enabled {
				args = append(args, "--disable")
			}
			n := NativeVMs{tool: mockTool(t, vmReply("UUID: "+testDomain, "dominfo", testDomain), vmReply("updated", args...), vmReply("UUID: "+testDomain+"\nAutostart: "+tc.report, "dominfo", testDomain))}
			ref, e := n.SetAutostart(WithGrant(t.Context(), "vm.autostart.update", []string{"vm:" + testDomain}), testDomain, tc.enabled)
			if (e == nil) != tc.ok || tc.ok && ref.Ref == "" {
				t.Fatalf("autostart = %+v, %v", ref, e)
			}
		})
	}
}

func TestVMUsageCounters(t *testing.T) {
	data := "Domain: 'server one'\n  state.state=1\n  cpu.time=18446744073709551615\n  balloon.current=4194304\n  block.0.rd.bytes=9544\n  block.0.path=/private/path"
	for _, tc := range []struct {
		name, data string
		ok         bool
	}{
		{"scoped counters", data, true}, {"sibling stats", strings.Replace(data, "server one", "server two", 1), false}, {"inactive", strings.Replace(data, "state.state=1", "state.state=5", 1), false}, {"second domain", data + "\nDomain: 'sibling'", false}, {"invalid counter", strings.Replace(data, "9544", "NaN", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := NativeVMs{tool: mockTool(t, vmReply("UUID: "+testDomain, "dominfo", testDomain), vmReply("server one", "domname", testDomain), vmReply(tc.data, "domstats", "--raw", "--state", "--cpu-total", "--balloon", "--block", testDomain))}
			result, e := n.Usage(t.Context(), testDomain)
			want := map[string]string{"cpu.time": "18446744073709551615", "balloon.current": "4194304", "block.0.rd.bytes": "9544"}
			if (e == nil) != tc.ok || tc.ok && !maps.Equal(want, result.Values) {
				t.Fatalf("usage = %+v, %v", result, e)
			}
		})
	}
}

func TestVMInventoryReturnsUUIDs(t *testing.T) {
	for _, data := range []string{testDomain + "\n" + otherDomain, "", testDomain + "\n" + testDomain, "display name"} {
		n := NativeVMs{tool: mockTool(t, vmReply(data, "list", "--all", "--uuid"))}
		ids, e := n.Domains(t.Context(), "")
		good := data == "" || strings.Contains(data, otherDomain)
		if good != (e == nil) {
			t.Fatal("inventory validity", e)
		}
		if good && data != "" && len(ids.Items) != 2 {
			t.Fatal("lost UUID")
		}
	}
}
