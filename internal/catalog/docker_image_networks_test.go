package catalog

import (
	"slices"
	"strings"
	"testing"
)

func TestImageUpdateNetworkTargets(t *testing.T) {
	update, _ := Find("docker.container", "update_image")
	id := strings.Repeat("a", 64)
	input := M{"target": id, "networks": []any{"web", "App.local-2"}}
	got, err := update.Targets(input)
	if err != nil || !slices.Equal(got, []string{id, "network:App.local-2", "network:web"}) {
		t.Fatalf("targets %v, error %v", got, err)
	}
	if !slices.Equal(input["networks"].([]any), []any{"App.local-2", "web"}) {
		t.Fatalf("uncanonicalized input: %v", input)
	}
	for _, key := range got {
		if !update.ValidScope(key) {
			t.Errorf("rejected grant %q", key)
		}
	}
	for _, input := range []M{{"target": id}, {"target": id, "networks": []any{}}} {
		got, err := update.Targets(input)
		if err != nil || !slices.Equal(got, []string{id}) || len(input) != 1 {
			t.Fatalf("default networks: input %v, targets %v, error %v", input, got, err)
		}
	}
	for _, name := range []string{"", "host", "bridge", "default", "none", id, "../web", "network:web", "*"} {
		if _, err := update.Targets(M{"target": id, "networks": []any{name}}); err == nil || update.ValidScope("network:"+name) {
			t.Errorf("accepted invalid network %q", name)
		}
	}
	for _, value := range []any{nil, "web", []any{true}, []any{"web", "other", "web"}} {
		if _, err := update.Targets(M{"target": id, "networks": value}); err == nil {
			t.Errorf("accepted invalid networks %v", value)
		}
	}
	for _, key := range []string{"App.local-2", "volume:web", "template:web"} {
		if update.ValidScope(key) {
			t.Errorf("accepted unrelated scope %q", key)
		}
	}
	deploy, _ := Find("docker.container", "update")
	if _, err := deploy.Targets(input); err == nil || deploy.ValidScope("network:web") {
		t.Fatal("template updates acquired image network scope")
	}
}
