package catalog

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestSchemaValidConjoinsConstraints(t *testing.T) {
	a, _ := Find("storage.array.status", "get")
	state := a.Output.Properties["state_enum"]
	if !state.Valid("ARRAY_STATE_STARTED") || state.Valid("made-up") {
		t.Fatal("state_enum disagrees with the published values")
	}
	s := Schema{Type: "string", Enum: []string{"a1", "b1", "a"}, Pattern: "^a", MinLength: new(2), OneOf: []Schema{pattern("1$")}}
	for value, want := range map[string]bool{"a1": true, "a2": false, "b1": false, "a": false} {
		if s.Valid(value) != want {
			t.Errorf("combined string constraints: Valid(%q) != %t", value, want)
		}
	}
	s.OneOf = append(s.OneOf, Str)
	if s.Valid("a1") {
		t.Error("accepted two matching oneOf branches")
	}
	for _, tc := range []struct {
		s Schema
		v any
	}{
		{Schema{Type: "number", Maximum: new(0)}, 0.5},
		{Schema{Type: "integer", OneOf: []Schema{Bool}}, float64(0)},
		{Schema{Type: "boolean", OneOf: []Schema{Str}}, true},
		{Schema{Type: "array", MaxItems: new(0), Items: &Str}, []any{"extra"}},
	} {
		if tc.s.Valid(tc.v) {
			t.Errorf("accepted value despite constraint: %v", tc.v)
		}
	}
}

func TestSRIOVCountBounds(t *testing.T) {
	a, _ := Find("hardware.sriov", "update")
	count := a.Input.OneOf[0].Properties["count"]
	b, err := json.Marshal(count)
	if err != nil || !bytes.Contains(b, []byte(`"minimum":0`)) || !bytes.Contains(b, []byte(`"maximum":65535`)) {
		t.Fatalf("published count bounds: %s, %v", b, err)
	}
	for n, want := range map[float64]bool{-1: false, 0: true, 0.5: false, 65535: true, 65536: false} {
		input := M{"target": "0000:01:00.0", "count": n}
		_, err := a.Targets(input)
		if a.Input.Valid(input) != want || (err == nil) != want {
			t.Errorf("count %v: schema=%t, targets error=%v", n, a.Input.Valid(input), err)
		}
	}
}
