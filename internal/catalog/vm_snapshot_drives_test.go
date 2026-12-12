package catalog

import "testing"

func TestExternalVMSnapshotDiskIdentifiers(t *testing.T) {
	const id = "450e02df-8390-42ee-bcb1-cfbaa47813db"
	const sibling = "450e02df-8390-42ee-bcb1-cfbaa47813dc"
	capture, ok := Find("vm.external_snapshot", "vm.external_snapshot.create")
	if !ok {
		t.Fatal("missing capture action")
	}
	provision, _ := Find("vm.disk", "vm.disk.create")
	for _, idrive := range []string{"vda", "sda", "hdc", "sdaa"} {
		scopes := []string{"vm:" + id, "snapshot:" + id + "/First", "vm-disk:" + id + "/" + idrive}
		for _, key := range scopes {
			if !capture.ValidScope(key) {
				t.Fatal("rejected snapshot permission", key)
			}
		}
		if !HasExternalSnapshotScopes(scopes) {
			t.Fatal("complete permission hidden")
		}
		scopes[0] = "vm:" + sibling
		if HasExternalSnapshotScopes(scopes) {
			t.Fatal("combined unrelated UUIDs")
		}
		in := M{"target": id, "name": "First", "drive": idrive, "confirm": true}
		if _, err := capture.Targets(in); err != nil {
			t.Fatal(idrive, err)
		}
		if idrive != "vda" && provision.Input.Properties["drive"].Valid(idrive) {
			t.Fatal("disk provisioning accepted unsupported bus", idrive)
		}
	}
	for _, wrong := range []string{"vda1", "sd", "hdc/sub", "../vda", "sda,snapshot=no"} {
		if capture.ValidScope("vm-disk:" + id + "/" + wrong) {
			t.Fatal("accepted invalid disk", wrong)
		}
	}
}
