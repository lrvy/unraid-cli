package catalog

import (
	"errors"
	"slices"
)

const (
	IgnoredReleaseList   = "software.os_update.ignored.list"
	IgnoredReleaseAdd    = "software.os_update.ignored.add"
	IgnoredReleaseRemove = "software.os_update.ignored.remove"
	IgnoredReleaseClear  = "software.os_update.ignored.clear"
)

// UnraidOsCheck accepts major.minor, an optional patch, and a release suffix.
// The value is a JSON selector and a literal grant; it never becomes a path.
const IgnoredReleasePattern = `^[0-9]+\.[0-9]+(\.[0-9]+)?(-[^\r\n]+)?$`

// maxIgnoredReleaseLength bounds a selector so one write can't mint tens of
// thousands of release-target keys for plan, receipt and authorization checks.
const maxIgnoredReleaseLength = 64

func ignoredReleaseActions() []Action {
	version := pattern(IgnoredReleasePattern)
	version.MaxLength = new(maxIgnoredReleaseLength)
	single := Object(map[string]Schema{"target": version}, "target")
	list := Object(map[string]Schema{"target": version})
	versions := Schema{Type: "array", Items: &version, MaxItems: new(maxExplicitTargets)}
	out := Object(map[string]Schema{"items": versions}, "items")
	run := runSchema(Object(map[string]Schema{"ref": Str}, "ref"))
	clearResult := runSchema(Object(map[string]Schema{"ref": Str}, "ref"))
	clearResult.Properties["targets"] = Schema{Type: "array", Items: &Str, MinItems: new(1)}
	reader := []string{"os_release_check"}
	requires := []string{"os_release_check", "php_cli", "system_unshare", "system_mount"}
	return []Action{
		{ID: IgnoredReleaseList, Effect: "read", Target: "release", Input: list, Output: out, Requires: reader, Evidence: "Ignored OS versions in native order, filtered to the selected release"},
		{ID: IgnoredReleaseAdd, Effect: "write", Target: "release", Input: single, Output: run, Preflight: true, Requires: requires, Evidence: "Selected release added to the native ignored version list and read back"},
		{ID: IgnoredReleaseRemove, Effect: "write", Target: "release", Input: single, Output: run, Preflight: true, Requires: requires, Evidence: "All instances of the selected release removed and other entries preserved"},
		{ID: IgnoredReleaseClear, Effect: "write", Target: "release", Input: Object(map[string]Schema{"versions": versions, "confirm": Bool}, "versions", "confirm"), Output: clearResult, Preflight: true, Requires: requires, Evidence: "The complete authorized version set cleared while other native fields are preserved"},
	}
}

func IgnoredReleaseWrite(action string) bool {
	return action == IgnoredReleaseAdd || action == IgnoredReleaseRemove || action == IgnoredReleaseClear
}

func ignoredReleaseClearTargets(input M) ([]string, error) {
	if input["confirm"] != true {
		return nil, errors.New("confirmation required")
	}
	versions := input["versions"].([]any)
	if len(versions) == 0 {
		return []string{"host"}, nil
	}
	if len(versions) > maxExplicitTargets {
		return nil, errors.New("too many ignored versions")
	}
	keys := make([]string, 0, len(versions))
	for _, v := range versions {
		s, ok := v.(string)
		if !ok || len(s) > maxIgnoredReleaseLength {
			return nil, errors.New("invalid ignored version")
		}
		keys = append(keys, "release:"+s)
	}
	slices.Sort(keys)
	if len(slices.Compact(slices.Clone(keys))) != len(keys) {
		return nil, errors.New("duplicate ignored version")
	}
	return keys, nil
}
