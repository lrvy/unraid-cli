package catalog

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestManagedMkdirEnqueueSchema(t *testing.T) {
	a, ok := Find("shares.jobs", "enqueue")
	if !ok {
		t.Fatal("missing enqueue")
	}
	g := strings.Repeat("a", 64)
	in := M{"generation": g, "operation": "mkdir", "share": "media", "path": "drafts/notes"}
	keys, err := a.Targets(in)
	if err != nil || !slices.Equal(keys, []string{"host", "share:media"}) {
		t.Fatal(keys, err)
	}
	for _, field := range []string{"source", "pattern", "job"} {
		bad := maps.Clone(in)
		bad[field] = g
		if _, err = a.Targets(bad); err == nil {
			t.Fatal("extra field accepted", field)
		}
	}
	for _, src := range []M{{"share": "media"}, {"source": "flash_config"}} {
		search := M{"generation": g, "operation": "search", "pattern": "*.md"}
		maps.Copy(search, src)
		if _, err := a.Targets(search); err != nil {
			t.Fatal("search enqueue regression", err)
		}
	}
}
