package catalog

import (
	"errors"
	"net/url"
	"path"
	"regexp"
	"slices"
)

// SoftwareUpdateCheck identifies the two manager checks that replace a cached manifest.
func SoftwareUpdateCheck(id string) bool {
	return id == "software.plugin.check_updates" || id == "software.language.check_updates"
}

// The native plugin manager passes this literal URL to its downloader.
var pluginHTTPSURL = regexp.MustCompile(`^https://(?:[a-zA-Z0-9.-]+|\[[0-9a-fA-F:.]+\])(?::[0-9]+)?/[a-zA-Z0-9./_%:~+-]+$`)

func ValidPluginSourceURL(raw, id string) bool {
	u, e := url.Parse(raw)
	return len(raw) <= 2048 && pluginHTTPSURL.MatchString(raw) && e == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && path.Base(u.Path) == id+".plg"
}

func softwareBatchAction(id, evidence string) Action {
	input := Object(map[string]Schema{"targets": array(targetSchema("plugin"), maxExplicitTargets)}, "targets")
	if id == "software.plugins.remove_selected" {
		input.Properties["confirm"] = Bool
		input.Required = append(input.Required, "confirm")
	}
	return Action{ID: id, Effect: "write", Target: "plugin", Input: input, Output: runSchema(Object(map[string]Schema{"ref": Str}, "ref")), Preflight: true, Requires: []string{"/boot/config/plugins", "plugin_manager"}, Evidence: evidence}
}
func softwareBatchTargets(m M) ([]string, error) {
	var out []string
	for _, v := range m["targets"].([]any) {
		key := "plugin:" + v.(string)
		if slices.Contains(out, key) {
			return nil, errors.New("duplicate plugin")
		}
		out = append(out, key)
	}
	return out, nil
}
