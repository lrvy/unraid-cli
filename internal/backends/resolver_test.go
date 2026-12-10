package backends

import (
	"errors"
	"testing"

	"github.com/lrvy/unraid-cli/internal/backends/graphql"
	"github.com/lrvy/unraid-cli/internal/capabilities"
	"github.com/lrvy/unraid-cli/internal/catalog"
)

func TestResolve(t *testing.T) {
	local, graph := LocalBackend{}, new(graphql.GraphQLBackend)
	r := NewResolver(local, graph)
	verified := capabilities.Fact{Reachable: true, Available: true, Version: graphql.VerifiedVersion + "+023a3ca0"}
	for _, tc := range []struct {
		mode, id string
		fact     capabilities.Fact
		want     string
	}{
		{"", "system.info.get", verified, "local"},
		{"local", "system.info.get", verified, "local"},
		{"graphql", "system.info.get", verified, "graphql"},
		{"graphql", "system.info.get", capabilities.Fact{Reachable: true, Available: true, Version: "4.38.0"}, "graphql"},
		{"graphql", "system.info.get", capabilities.Fact{Reachable: true, Available: true, Version: "4.37.11"}, ""},
		{"graphql", "docker.inspect.get", verified, ""},
		{"graphql", "system.info.get", capabilities.Fact{}, ""},
		{"auto", "system.info.get", verified, "graphql"},
		{"auto", "system.info.get", capabilities.Fact{Reachable: true, Available: true, Version: "4.37.11"}, "local"},
		{"auto", "system.info.get", capabilities.Fact{}, "local"},
		{"auto", "system.info.get", capabilities.Fact{Reachable: true}, ""},
		{"auto", "system.info.get", capabilities.Fact{Reachable: true, Available: true, Version: "5.0.0"}, "local"},
		{"auto", "docker.inspect.get", verified, "local"},
		{"auto", "unregistered.get", verified, ""},
	} {
		s := capabilities.Snapshot{Keys: map[string]capabilities.Fact{"graphql": tc.fact}}
		b, err := r.Resolve(catalog.Action{ID: tc.id, Effect: "read", Backend: tc.mode}, s)
		if tc.want == "" {
			if _, ok := errors.AsType[ErrCapabilityUnavailable](err); !ok || b != nil {
				t.Fatalf("%s %s: got %v, %v", tc.mode, tc.id, b, err)
			}
		} else if err != nil || b.Name() != tc.want {
			t.Fatalf("%s %s: want %s, got %v, %v", tc.mode, tc.id, tc.want, b, err)
		}
	}
}
