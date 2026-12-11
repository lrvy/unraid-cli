package catalog

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestManagedMkdirUndoSchema(t *testing.T) {
	action, _ := Find("shares.jobs", "undo")
	plain := M{"generation": strings.Repeat("a", 64), "job": strings.Repeat("b", 64), "confirm": true}
	typed := maps.Clone(plain)
	maps.Copy(typed, M{"operation": "mkdir", "share": "media", "path": "album/new"})
	for _, tc := range []struct {
		form M
		keys []string
	}{{plain, []string{"host"}}, {typed, []string{"host", "share:media"}}} {
		keys, err := action.Targets(tc.form)
		if err != nil || !slices.Equal(keys, tc.keys) {
			t.Fatal(keys, err)
		}
	}
	for _, key := range []string{"operation", "share", "path", "job", "generation", "confirm"} {
		bad := maps.Clone(typed)
		delete(bad, key)
		if _, err := action.Targets(bad); err == nil {
			t.Fatal("accepted partial typed undo", key)
		}
	}
	for _, drift := range []M{{"operation": "search"}, {"confirm": false}, {"source": "flash_config"}, {"path": "../unrelated"}} {
		bad := maps.Clone(typed)
		maps.Copy(bad, drift)
		if _, err := action.Targets(bad); err == nil {
			t.Fatal("accepted invalid undo", drift)
		}
	}
}
