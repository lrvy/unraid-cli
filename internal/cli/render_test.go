package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestRenderJSONIsRaw(t *testing.T) {
	var b bytes.Buffer
	if e := render(&b, []byte(` {"a":1} `), "json"); e != nil {
		t.Fatal(e)
	}
	if strings.TrimSpace(b.String()) != `{"a":1}` {
		t.Fatalf("json mode: %q", b.String())
	}
}

func TestRenderJSONLOneObjectPerLine(t *testing.T) {
	var b bytes.Buffer
	if e := render(&b, []byte(`[{"id":"a"},{"id":"b"}]`), "jsonl"); e != nil {
		t.Fatal(e)
	}
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 2 || lines[0] != `{"id":"a"}` {
		t.Fatalf("jsonl: %q", b.String())
	}
}

func TestRenderTableObject(t *testing.T) {
	var b bytes.Buffer
	if e := render(&b, []byte(`{"state":"STARTED","disks":{"present":3}}`), "table"); e != nil {
		t.Fatal(e)
	}
	out := b.String()
	for _, want := range []string{"state", "STARTED", "disks.present", "3"} {
		if !strings.Contains(out, want) {
			t.Fatalf("table missing %q in %q", want, out)
		}
	}
}

func TestRenderTableRows(t *testing.T) {
	var b bytes.Buffer
	if e := render(&b, []byte(`[{"chip":"hwmon0","value":41000},{"chip":"hwmon1","value":39000}]`), "table"); e != nil {
		t.Fatal(e)
	}
	out := b.String()
	if !strings.Contains(out, "CHIP") || !strings.Contains(out, "hwmon1") {
		t.Fatalf("rows table: %q", out)
	}
}

func TestRenderRejectsUnknownMode(t *testing.T) {
	var b bytes.Buffer
	if e := render(&b, []byte(`{}`), "yaml"); e == nil {
		t.Fatal("accepted an unknown output mode")
	}
}
