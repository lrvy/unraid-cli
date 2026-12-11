package server

import (
	"context"
	"maps"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

// A changing fixture generation separates gateway plan and replay checks from
// the adapter's tests for DockerMan files and network discovery.
type dockerIPAMGatewayFixture struct {
	*adapters.Docker
	input               M
	version, receipt    string
	inspections, writes int
}

func (d *dockerIPAMGatewayFixture) DockerIPAMVersion(_ context.Context, input map[string]any) (string, error) {
	d.inspections++
	if !reflect.DeepEqual(input, d.input) {
		return "", adapters.ErrNotApplied
	}
	return d.version, nil
}

func (d *dockerIPAMGatewayFixture) UpdateDockerIPAM(_ context.Context, input map[string]any, approved string) (adapters.Reference, error) {
	d.writes++
	if approved != d.version || !reflect.DeepEqual(input, d.input) {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	d.version = d.receipt
	return adapters.Reference{Ref: d.receipt}, nil
}

func TestDockerGatewayInterfaceIPAM(t *testing.T) {
	const action, scope = catalog.DockerIPAMUpdate, "docker-interface:br4"
	input := M{"target": "br4", "family": "ipv4", "enabled": true, "pool": "192.0.2.128/25"}
	d := &dockerIPAMGatewayFixture{
		Docker: adapters.NewDocker(filepath.Join(gatewayDockerRoot(t), "absent.sock")),
		input:  input, version: disk.Hash([]byte("br4 original")), receipt: disk.Hash([]byte("br4 applied")),
	}
	h := newDockerGatewayHarness(t, d, scope)
	// Permit both actions to establish that their scopes are independent.
	h.state.Tokens[0].Actions = []string{action, "docker.settings.update"}
	h.save()
	h.deny(action, M{"target": "br5", "family": "ipv4", "enabled": false})
	h.deny("docker.settings.update", M{"target": "host", "stop_timeout": 30})
	h.state.Tokens[0].Targets = []string{"host"}
	h.save()
	h.deny(action, input)
	if d.inspections != 0 || d.writes != 0 {
		t.Fatal("an out-of-scope request reached the adapter")
	}
	h.state.Tokens[0].Targets = []string{scope}
	h.save()

	plan, path, verb := gatewayDockerPaths(action)
	p := check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": input}), 200)
	if p["versions"].(M)[scope] != d.version {
		t.Fatal("approved IPAM generation missing from the plan")
	}
	otherPool := maps.Clone(input)
	otherPool["pool"] = "192.0.2.192/26"
	check(t, h.req("POST", path, h.admin, "altered-pool", M{"plan": p["id"], "input": otherPool}), 409)
	d.version = disk.Hash([]byte("br4 replaced"))
	const staleKey = "stale-interface-ipam"
	check(t, h.req("POST", path, h.admin, staleKey, M{"plan": p["id"], "input": input}), 409)
	check(t, h.req("GET", "/runs/by-request/"+staleKey, h.admin, "", nil), 404)
	if d.writes != 0 {
		t.Fatal("IPAM dispatch started after the approved interface generation changed")
	}

	const key = "apply-interface-ipam"
	run := h.apply(action, input, key, scope, d.receipt)
	if d.writes != 1 {
		t.Fatal("IPAM replay dispatched the mutation again")
	}
	// An older receipt must remain queryable after a later external change.
	d.version = disk.Hash([]byte("br4 edited later"))
	replayed := check(t, h.req("POST", path, h.admin, key, M{"input": input}), 200)
	if !reflect.DeepEqual(run, replayed) || d.writes != 1 {
		t.Fatal("replay after another interface edit changed the receipt or dispatched a write")
	}
	h.state.Tokens[0].Targets = []string{"docker-interface:br5"}
	h.save()
	check(t, h.req("GET", "/runs/by-request/"+key, h.admin, "", nil), 403)
	check(t, h.req("POST", path, h.admin, key, M{"input": input}), 403)
	if d.writes != 1 {
		t.Fatal("replay after scope revocation dispatched a write")
	}
}
