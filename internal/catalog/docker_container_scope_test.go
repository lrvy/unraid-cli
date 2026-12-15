package catalog

import (
	"strings"
	"testing"
)

// Container grants accept the bare full ID and the qualified "container:<id>"
// form. Other container actions keep using the bare ID as their target key.
func TestContainerScopeAcceptsQualifiedID(t *testing.T) {
	id := strings.Repeat("a", 64)
	for _, verb := range []string{"stop", "start", "restart", "pause", "unpause"} {
		a, ok := Find("docker.lifecycle", verb)
		if !ok {
			t.Fatalf("missing lifecycle action %s", verb)
		}
		if !a.ValidScope(id) || !a.ValidScope("container:"+id) {
			t.Errorf("lifecycle %s rejected a container grant", verb)
		}
	}
	for _, verb := range []string{"remove", "inspect", "update"} {
		a, ok := Find("docker.container", verb)
		if !ok {
			t.Fatalf("missing container action %s", verb)
		}
		if !a.ValidScope(id) || !a.ValidScope("container:"+id) {
			t.Errorf("container %s rejected a container grant", verb)
		}
		for _, bad := range []string{"", "container:", "container:" + strings.Repeat("a", 63), "container:" + strings.Repeat("A", 64), "container:" + id + "x", "hindsight-eval"} {
			if a.ValidScope(bad) {
				t.Errorf("container %s accepted invalid grant %q", verb, bad)
			}
		}
	}
}
