package adapters

import (
	"bytes"
	"slices"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func TestIgnoredDocumentPreservesNativeValuesAndBytes(t *testing.T) {
	raw := []byte(`{ "unexpected" : [1.000, {"opaque":"\\u0041"}], "updateOsIgnoredReleases" : {"0":"7.4","2":"7.4.1-rc.1","4":"7.4"} }`)
	doc, err := parseIgnoredDocument(raw, true)
	if err != nil || !slices.Equal(doc.versions, []string{"7.4", "7.4.1-rc.1", "7.4"}) {
		t.Fatal(doc, err)
	}
	wantSibling := []byte(`{ "unexpected" : [1.000, {"opaque":"\\u0041"}], "updateOsIgnoredReleases" : `)
	for _, tc := range []struct {
		action string
		input  []string
		want   string
	}{
		{catalog.IgnoredReleaseAdd, []string{"7.4"}, `["7.4","7.4.1-rc.1","7.4","7.4"]`},
		{catalog.IgnoredReleaseRemove, []string{"7.4"}, `["7.4.1-rc.1"]`},
		{catalog.IgnoredReleaseClear, []string{"7.4.1-rc.1", "7.4"}, `[]`},
	} {
		after, remove, err := doc.change(tc.action, tc.input, raw)
		if err != nil || remove || string(after) != string(wantSibling)+tc.want+" }" {
			t.Fatal(tc.action, string(after), remove, err)
		}
	}
	for _, v := range [][]string{{"7.4"}, {"7.4", "7.4", "7.4.1-rc.1"}, {}} {
		if _, _, err = doc.change(catalog.IgnoredReleaseClear, v, raw); err == nil {
			t.Fatal("accepted incomplete or duplicate selection", v)
		}
	}
	for _, data := range []string{`{"updateOsIgnoredReleases":[],"updateOsIgnoredReleases":[]}`, `{"updateOsIgnoredReleases":["7.4",42]}`, `{"updateOsIgnoredReleases":"7.4.1"}`, `{} {}`, `["7.4.1"]`} {
		if _, err := parseIgnoredDocument([]byte(data), true); err == nil {
			t.Fatal("accepted ambiguous state", data)
		}
	}
	for _, data := range []string{"", "{}", "[]", "{ \"unrelated\": true }"} {
		doc, err := parseIgnoredDocument([]byte(data), data != "")
		if err != nil {
			t.Fatal(data, err)
		}
		next, _, err := doc.change(catalog.IgnoredReleaseAdd, []string{"7.4.0"}, []byte(data))
		if err != nil {
			t.Fatal(err)
		}
		doc, err = parseIgnoredDocument(next, true)
		if err != nil || !slices.Equal(doc.versions, []string{"7.4.0"}) {
			t.Fatal(string(next), err)
		}
		after, remove, err := doc.change(catalog.IgnoredReleaseClear, []string{"7.4.0"}, next)
		if err != nil || remove == bytes.Contains(next, []byte("unrelated")) || !remove && !bytes.Contains(after, []byte(`"unrelated": true`)) {
			t.Fatal(string(after), remove, err)
		}
	}
}
