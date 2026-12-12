package server

import (
	"encoding/json"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	apipb "github.com/lrvy/unraid-cli/internal/apipb"
	"github.com/lrvy/unraid-cli/internal/adapters"
)

// The .proto file is the IDL of record; the HTTP bodies are plain JSON structs
// so integers stay numbers (protojson renders int64 as a string). This test
// keeps both in lockstep: every proto field must appear in the JSON body and
// nothing may appear that the IDL does not declare.
func TestProtoIDLMatchesWireBodies(t *testing.T) {
	cases := []struct {
		name  string
		msg   protoreflect.MessageDescriptor
		body  any
		extra map[string]bool // JSON keys that are transport-only
	}{
		{
			name: "ArrayStatus",
			msg:  (&apipb.ArrayStatus{}).ProtoReflect().Descriptor(),
			body: func() any {
				b, _ := arrayStatusBodyFrom(adapters.Fields{Values: map[string]string{
					"mdState": "STARTED", "fsState": "Started", "mdNumDisks": "1",
					"mdNumMissing": "0", "mdNumDisabled": "0", "mdNumInvalid": "0",
				}})
				return b
			}(),
		},
		{
			name: "ParityStatus",
			msg:  (&apipb.ParityStatus{}).ProtoReflect().Descriptor(),
			body: func() any {
				b, _ := parityStatusBodyFrom(adapters.Fields{Values: map[string]string{"mdState": "STARTED"}})
				return b
			}(),
		},
		{
			name: "SensorsBody",
			msg:  (&apipb.SensorsBody{}).ProtoReflect().Descriptor(),
			body: func() any {
				b, _ := sensorsBodyFrom(adapters.Fields{Values: map[string]string{"hwmon0/temp1_input": "41000"}})
				return b
			}(),
		},
		{
			name: "VmUsage",
			msg:  (&apipb.VmUsage{}).ProtoReflect().Descriptor(),
			body: func() any {
				b, _ := usageBodyFrom(adapters.Fields{Values: map[string]string{"cpu.time": "1", "block.0.rd.bytes": "2"}})
				return b
			}(),
		},
	}
	for _, tc := range cases {
		raw, e := json.Marshal(tc.body)
		if e != nil {
			t.Fatalf("%s: %v", tc.name, e)
		}
		var wire map[string]any
		if json.Unmarshal(raw, &wire) != nil {
			t.Fatalf("%s: body is not an object", tc.name)
		}
		want := map[string]bool{}
		for i := 0; i < tc.msg.Fields().Len(); i++ {
			want[string(tc.msg.Fields().Get(i).Name())] = true
		}
		for k := range want {
			if _, ok := wire[k]; !ok {
				t.Fatalf("%s: IDL field %q missing from the body", tc.name, k)
			}
		}
		for k := range wire {
			if tc.extra[k] {
				continue
			}
			if !want[k] {
				t.Fatalf("%s: body field %q is not declared in the IDL", tc.name, k)
			}
		}
	}
}
