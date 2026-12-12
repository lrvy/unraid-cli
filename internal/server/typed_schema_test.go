package server

import (
	"encoding/json"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
)

func fieldsWith(kv ...string) adapters.Fields {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return adapters.Fields{Values: m}
}

func validJSON(t *testing.T, a catalog.Action, body any) bool {
	t.Helper()
	b, e := json.Marshal(body)
	if e != nil {
		t.Fatal(e)
	}
	var v any
	if json.Unmarshal(b, &v) != nil {
		t.Fatal("marshal round trip")
	}
	return a.Output.Valid(v)
}

func TestTypedBodiesValidateAgainstCatalog(t *testing.T) {
	acts := map[string]catalog.Action{}
	for _, a := range catalog.Actions {
		acts[a.ID] = a
	}
	sensors, e := sensorsBodyFrom(fieldsWith("hwmon0/temp1_input", "41000"))
	if e != nil || !validJSON(t, acts["hardware.sensors.get"], sensors) {
		sb, _ := json.Marshal(acts["hardware.sensors.get"].Output)
		t.Fatalf("sensors body invalid: %v %+v schema=%s", e, sensors, sb)
	}
	empty, _ := sensorsBodyFrom(fieldsWith())
	if !validJSON(t, acts["hardware.sensors.get"], empty) {
		t.Fatalf("empty sensors body invalid: %+v", empty)
	}
	usage, e := usageBodyFrom(fieldsWith("cpu.time", "15500", "block.0.rd.bytes", "512", "balloon.current", "1048576"))
	if e != nil || !validJSON(t, acts["vm.usage.get"], usage) {
		t.Fatalf("usage body invalid: %v %+v", e, usage)
	}
	array, _ := arrayStatusBodyFrom(fieldsWith("mdState", "STARTED", "fsState", "Started", "configValid", "yes", "mdNumDisks", "3"))
	if !validJSON(t, acts["storage.array.status.get"], array) {
		t.Fatalf("array body invalid: %+v", array)
	}
	parity, _ := parityStatusBodyFrom(fieldsWith("mdState", "STARTED", "mdResync", "1024", "mdResyncSize", "2048"))
	if !validJSON(t, acts["storage.parity.status"], parity) {
		sb, _ := json.Marshal(acts["storage.parity.status"].Output)
		t.Fatalf("parity body invalid: %+v schema=%s", parity, sb)
	}
}
