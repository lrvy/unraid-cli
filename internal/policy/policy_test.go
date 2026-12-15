package policy

import (
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
)

func TestActionTargetPairing(t *testing.T) {
	p := Policy{State: config.Default()}
	p.State.Mode = config.RW
	inspect, _ := catalog.Find("docker.inspect", "get")
	stop, _ := catalog.Find("docker.lifecycle", "stop")
	inventory, _ := catalog.Find("docker.container", "list")
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	token := config.Token{
		Actions: []string{inventory.ID}, Targets: []string{a, b, "host"},
		Grants: []config.Grant{
			{Action: inspect.ID, Targets: []string{"container:" + a}},
			{Action: stop.ID, Targets: []string{b}},
		},
	}
	if !p.Visible(token, inspect) || !p.Visible(token, stop) || !p.Allowed(token, inspect, a) || !p.Allowed(token, stop, b) {
		t.Fatal("denied an assigned action/target pair")
	}
	if p.Allowed(token, inspect, b) || p.Allowed(token, stop, a) || p.Allowed(token, stop, "container:"+a) || p.Allowed(token, inspect, "*") {
		t.Fatal("target escaped its grant")
	}
	if p.Visible(token, inventory) || p.Allowed(token, inventory, "host") {
		t.Fatal("legacy summaries authorized host inventory")
	}
	p.State.Domains["docker"] = config.RO
	if p.Visible(token, stop) || p.Allowed(token, stop, b) || !p.Allowed(token, inspect, a) {
		t.Fatal("domain ceiling not respected")
	}
	p.State.Mode, p.State.Domains["docker"] = config.RO, config.RW
	if p.Visible(token, stop) || p.Allowed(token, stop, b) || !p.Allowed(token, inspect, a) {
		t.Fatal("global ceiling not respected")
	}
	token.Revoked = new(time.Now())
	if p.Visible(token, inspect) || p.Allowed(token, inspect, a) {
		t.Fatal("revoked grant remained active")
	}
}

func TestEmptyGrantNeverFallsBack(t *testing.T) {
	p := Policy{State: config.Default()}
	a, _ := catalog.Find("system.info", "get")
	for _, grants := range [][]config.Grant{{}, {{Action: a.ID}}, {{Action: a.ID, Targets: []string{}}}} {
		token := config.Token{Grants: grants}
		if p.Visible(token, a) || p.Allowed(token, a, "host") || p.Allowed(token, a, "*") {
			t.Fatal("empty grant became unrestricted")
		}
	}
}

func TestLegacyToken(t *testing.T) {
	p := Policy{State: config.Default()}
	p.State.Mode = config.RW
	inspect, _ := catalog.Find("docker.inspect", "get")
	stop, _ := catalog.Find("docker.lifecycle", "stop")
	inventory, _ := catalog.Find("docker.container", "list")
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	token := config.Token{Actions: []string{inspect.ID, stop.ID}, Targets: []string{"container:" + a, b}}
	for _, action := range []catalog.Action{inspect, stop} {
		if !p.Visible(token, action) || !p.Allowed(token, action, a) || !p.Allowed(token, action, b) || p.Allowed(token, action, "*") {
			t.Fatal("legacy Cartesian grants changed")
		}
	}
	token.Targets = nil
	if !p.Allowed(token, stop, "*") || p.Visible(token, inventory) {
		t.Fatal("nil targets must not expand the action list")
	}
	token.Actions = nil
	if !p.Allowed(token, inventory, "host") || !p.Allowed(token, stop, a) {
		t.Fatal("nil legacy lists must remain unrestricted")
	}
	for _, empty := range []config.Token{{Actions: []string{}}, {Targets: []string{}}} {
		if p.Visible(empty, inspect) || p.Allowed(empty, inspect, a) {
			t.Fatal("empty legacy list granted access")
		}
	}
}

func TestGroupScopes(t *testing.T) {
	p := Policy{State: config.Default()}
	p.State.Mode = config.RW
	for _, tier := range []string{"read", "write", "exec", "unknown"} {
		token := config.Token{Groups: []string{"docker:" + tier}}
		for _, a := range catalog.Actions {
			want := a.Domain() == "docker" && (a.Effect == tier || tier == "write" && a.Effect == "read")
			if p.Visible(token, a) != want || p.Allowed(token, a, strings.Repeat("a", 64)) != want || p.Allowed(token, a, "*") != want {
				t.Errorf("docker:%s on %s: want access = %t", tier, a.ID, want)
			}
		}
	}
	token := config.Token{Groups: []string{"docker:write", "docker:exec"}}
	inspect, _ := catalog.Find("docker.inspect", "get")
	stop, _ := catalog.Find("docker.lifecycle", "stop")
	exec, _ := catalog.Find("docker.container", "exec")
	p.State.Domains["docker"] = config.RO
	if !p.Visible(token, inspect) || p.Visible(token, stop) || p.Visible(token, exec) {
		t.Fatal("groups escaped read-only domain ceiling")
	}
	token.Revoked = new(time.Now())
	if p.Visible(token, inspect) {
		t.Fatal("revoked group token remained visible")
	}
}

func TestWildcardStaysWithItsAction(t *testing.T) {
	p := Policy{State: config.Default()}
	p.State.Mode = config.RW
	inspect, _ := catalog.Find("docker.inspect", "get")
	stop, _ := catalog.Find("docker.lifecycle", "stop")
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	reader := config.Token{Groups: []string{"docker:read"}}
	var token config.Token
	if err := token.SetGrants(append(reader.EffectiveGrants(), config.Grant{Action: stop.ID, Targets: []string{a}})); err != nil {
		t.Fatal(err)
	}
	if !p.Allowed(token, inspect, b) || !p.Allowed(token, stop, a) || p.Allowed(token, stop, b) || p.Allowed(token, stop, "*") {
		t.Fatal("wildcard was ignored or leaked between actions")
	}
}
