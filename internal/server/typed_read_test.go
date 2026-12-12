package server

import (
	"encoding/json"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
)

func TestArrayStatusBodyIsTyped(t *testing.T) {
	body, err := arrayStatusBodyFrom(adapters.Fields{Values: map[string]string{
		"mdState": "STARTED", "fsState": "Started", "startMode": "Normal",
		"configValid": "yes", "sbClean": "yes", "shareMoverActive": "no",
		"mdNumDisks": "3", "mdNumMissing": "0", "mdNumDisabled": "1", "mdNumInvalid": "0",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !body.Started || !body.ConfigValid || body.MoverActive {
		t.Fatalf("booleans: %+v", body)
	}
	if body.Disks.Present != 3 || body.Disks.Disabled != 1 {
		t.Fatalf("counts: %+v", body.Disks)
	}
	b, _ := json.Marshal(body)
	var wire map[string]any
	if json.Unmarshal(b, &wire) != nil {
		t.Fatal("not an object")
	}
	if _, ok := wire["disks"].(map[string]any); !ok {
		t.Fatalf("disks is not an object: %T", wire["disks"])
	}
	if _, ok := wire["started"].(bool); !ok {
		t.Fatalf("started is not a boolean: %T", wire["started"])
	}
}

func TestParityStatusBodyIsTyped(t *testing.T) {
	body, err := parityStatusBodyFrom(adapters.Fields{Values: map[string]string{
		"mdState": "STARTED", "mdResync": "1048576", "mdResyncSize": "8388608",
		"mdResyncAction": "recon P", "mdResyncDt": "5000", "mdResyncPos": "209715",
		"sbSyncErrs": "0", "mdResyncCorr": "2",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !body.Active || body.Position != 1048576 || body.Size != 8388608 || body.Corrections != 2 {
		t.Fatalf("parity body: %+v", body)
	}
	// An idle counter means no active build, even with an action label set.
	idle, err := parityStatusBodyFrom(adapters.Fields{Values: map[string]string{
		"mdState": "STARTED", "mdResync": "0", "mdResyncAction": "check P",
	}})
	if err != nil || idle.Active {
		t.Fatalf("idle parity: %+v %v", idle, err)
	}
}

func TestTypedBodiesRejectGarbageCounters(t *testing.T) {
	if _, err := parityStatusBodyFrom(adapters.Fields{Values: map[string]string{"mdResync": "twelve"}}); err == nil {
		t.Fatal("accepted a non-numeric counter")
	}
}
