package adapters

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"regexp"
	"slices"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

const ignoredVersionsKey = "updateOsIgnoredReleases"

var ignoredVersionSyntax = regexp.MustCompile(catalog.IgnoredReleasePattern)

type ignoredDocument struct {
	versions          []string
	fields            int
	start, end, close int
}

func ignoredValues(raw []byte) ([]string, error) {
	var versions []string
	if len(raw) == 0 {
		return nil, errTarget
	}
	switch raw[0] {
	case '[':
		if json.Unmarshal(raw, &versions) != nil {
			return nil, errTarget
		}
	case '{':
		// PHP's getIgnoredReleases uses array_values for associative JSON
		// arrays too. Preserve insertion order for existing native files.
		dec := json.NewDecoder(bytes.NewReader(raw))
		if _, err := dec.Token(); err != nil {
			return nil, errTarget
		}
		seen := map[string]bool{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, errTarget
			}
			k, ok := key.(string)
			if !ok || seen[k] {
				return nil, errTarget
			}
			seen[k] = true
			var v string
			if dec.Decode(&v) != nil {
				return nil, errTarget
			}
			versions = append(versions, v)
		}
	default:
		return nil, errTarget
	}
	for _, v := range versions {
		if !ignoredVersionSyntax.MatchString(v) {
			return nil, errTarget
		}
	}
	return versions, nil
}

// Record the byte span of the one field that we manage. Replacing it leaves
// other JSON values, their spelling, whitespace and key ordering intact.
func parseIgnoredDocument(raw []byte, present bool) (ignoredDocument, error) {
	doc := ignoredDocument{start: -1}
	if !present {
		return doc, nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	tok, err := d.Token()
	if err != nil {
		return doc, err
	}
	if tok == json.Delim('[') {
		// The native PHP writer also represents an empty object as [].
		if d.More() {
			return doc, errTarget
		}
		tok, err = d.Token()
		if err != nil || tok != json.Delim(']') {
			return doc, errTarget
		}
	} else if tok == json.Delim('{') {
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return doc, err
			}
			var value json.RawMessage
			if err = d.Decode(&value); err != nil {
				return doc, err
			}
			doc.fields++
			if key == ignoredVersionsKey {
				if doc.start != -1 {
					return doc, errTarget
				}
				doc.end = int(d.InputOffset())
				doc.start = doc.end - len(value)
				doc.versions, err = ignoredValues(value)
				if err != nil {
					return doc, err
				}
			}
		}
		tok, err = d.Token()
		if err != nil || tok != json.Delim('}') {
			return doc, errTarget
		}
		doc.close = int(d.InputOffset()) - 1
	} else {
		return doc, errTarget
	}
	if _, err = d.Token(); !errors.Is(err, io.EOF) {
		return doc, errTarget
	}
	return doc, nil
}

func ignoredReleaseSet(v []string) []string {
	set := make(map[string]struct{}, len(v))
	for _, key := range v {
		set[key] = struct{}{}
	}
	return slices.Sorted(maps.Keys(set))
}

func (doc ignoredDocument) change(action string, versions []string, raw []byte) (after []byte, remove bool, err error) {
	for _, v := range versions {
		if !ignoredVersionSyntax.MatchString(v) {
			return nil, false, errTarget
		}
	}
	value := slices.Clone(doc.versions)
	switch action {
	case catalog.IgnoredReleaseAdd:
		if len(versions) != 1 {
			return nil, false, errTarget
		}
		value = append(value, versions[0])
	case catalog.IgnoredReleaseRemove:
		if len(versions) != 1 || doc.start < 0 {
			return nil, false, errTarget
		}
		value = slices.DeleteFunc(value, func(v string) bool { return v == versions[0] })
	case catalog.IgnoredReleaseClear:
		approved := ignoredReleaseSet(versions)
		if len(approved) != len(versions) || !slices.Equal(approved, ignoredReleaseSet(doc.versions)) {
			return nil, false, errTarget
		}
		if doc.fields == 0 || doc.fields == 1 && doc.start >= 0 {
			return nil, true, nil
		}
		if doc.start < 0 {
			return bytes.Clone(raw), false, nil
		}
		value = nil
	default:
		return nil, false, errTarget
	}
	if value == nil {
		value = []string{}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, false, err
	}
	if doc.start >= 0 {
		out := append(bytes.Clone(raw[:doc.start]), encoded...)
		return append(out, raw[doc.end:]...), false, nil
	}
	field := append([]byte(`"updateOsIgnoredReleases":`), encoded...)
	if doc.close <= 0 {
		return append(append([]byte("{"), field...), '}'), false, nil
	}
	out := bytes.Clone(raw[:doc.close])
	if doc.fields > 0 {
		out = append(out, ',')
	}
	return append(append(out, field...), raw[doc.close:]...), false, nil
}
