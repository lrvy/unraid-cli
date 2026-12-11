package catalog

import "testing"

func TestPinnedPluginSourceURL(t *testing.T) {
	for _, raw := range []string{
		"https://example.org/downloads/release-2.0/plugin.plg",
		"https://127.0.0.1:9443/plugin.plg",
		"https://[::1]:9443/plugin.plg",
		"https://example.org/tags/release%201/plugin.plg",
	} {
		if !ValidPluginSourceURL(raw, "plugin") {
			t.Errorf("refused HTTPS source %q", raw)
		}
	}
	for _, raw := range []string{
		"http://example.org/plugin.plg",
		"https://example.org/tag with spaces/plugin.plg",
		"https://example.org/tag(legacy)/plugin.plg",
		"https://example.org/plugin.plg?preview=1",
		"https://example.org/another.plg",
	} {
		if ValidPluginSourceURL(raw, "plugin") {
			t.Errorf("accepted unexpected source %q", raw)
		}
	}
}
