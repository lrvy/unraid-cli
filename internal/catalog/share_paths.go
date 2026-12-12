package catalog

import (
	"io/fs"
	"strings"
	"unicode"
)

// ValidShareFilePath accepts relative entries outside the agent's private staging directories.
func ValidShareFilePath(name string) bool {
	if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\\x00") {
		return false
	}
	for component := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(component, ".unraid-cli-") {
			return false
		}
	}
	return true
}

// ValidShareQueueDirectoryPath also excludes control characters, including the WebGUI
// carriage-return delimiter for multiple source selections.
func ValidShareQueueDirectoryPath(name string) bool {
	return len(name) <= 4096 && strings.IndexFunc(name, unicode.IsControl) < 0 && ValidShareFilePath(name)
}
