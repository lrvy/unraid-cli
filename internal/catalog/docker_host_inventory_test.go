package catalog

import "testing"

func TestDockerContainerListIsHostScoped(t *testing.T) {
	var a Action
	found := false
	for _, cand := range Actions {
		if cand.ID == "docker.container.list" {
			a, found = cand, true
			break
		}
	}
	if !found {
		t.Fatal("docker.container.list not found")
	}
	if a.Effect != "read" {
		t.Fatalf("effect = %q, want read", a.Effect)
	}
	if a.Target != "host" {
		t.Fatalf("target kind = %q, want host", a.Target)
	}
	for _, in := range []M{{}, {"target": "host"}} {
		got, err := a.Targets(in)
		if err != nil {
			t.Fatalf("Targets(%v): %v", in, err)
		}
		if len(got) != 1 || got[0] != "host" {
			t.Fatalf("Targets(%v) = %v, want [host]", in, got)
		}
	}
}
