package server

import "strings"

// The catalog has already required confirmation and sorted the complete,
// duplicate-free set. The host grant represents clearing a verified empty set.
func ignoredSelections(op operation) []string {
	versions := make([]string, 0, len(op.targets))
	for _, target := range op.targets {
		if v, ok := strings.CutPrefix(target, "release:"); ok {
			versions = append(versions, v)
		}
	}
	return versions
}
