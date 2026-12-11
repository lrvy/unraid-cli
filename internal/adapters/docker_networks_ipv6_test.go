package adapters

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

// The Engine may report pools in either order and may omit EnableIPv4 on older APIs.
func inspectedDualStack(t *testing.T) engineNetwork {
	t.Helper()
	var n engineNetwork
	err := json.Unmarshal([]byte(`{"Name":"demo","Driver":"bridge","Scope":"local","EnableIPv6":true,"Internal":true,
		"IPAM":{"Driver":"default","Config":[{"Subnet":"fd45:34::/64","Gateway":"fd45:34::7"},
			{"Subnet":"10.89.0.0/24","Gateway":"10.89.0.9"}]}}`), &n)
	if err != nil {
		t.Fatal(err)
	}
	n.ID = strings.Repeat("a", 64)
	return n
}

func TestDockerDualStackNetworkRollback(t *testing.T) {
	const action = "docker.network.update"
	for _, failure := range []string{"create rejected", "wrong readback", "same name different owner", "candidate acquired endpoint"} {
		t.Run(failure, func(t *testing.T) {
			old := inspectedDualStack(t)
			active := &old
			candidateID, restoredID := strings.Repeat("b", 64), strings.Repeat("c", 64)
			otherID := strings.Repeat("d", 64)
			var removed []string
			var creates int
			d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
				switch {
				case r.Method == "GET" && r.URL.Path == "/networks/demo":
					if active == nil {
						return dockerResponse(404, nil), nil
					}
					return dockerResponse(200, active), nil
				case r.Method == "DELETE" && active != nil && r.URL.Path == "/networks/"+active.ID:
					removed = append(removed, active.ID)
					active = nil
					return dockerResponse(204, nil), nil
				case r.Method == "POST" && r.URL.Path == "/networks/create" && active == nil:
					creates++
					var n engineNetwork
					if err := json.NewDecoder(r.Body).Decode(&n); err != nil {
						t.Fatal(err)
					}
					if n.Name != "demo" || n.Driver != "bridge" || n.IPAM.Driver != "default" || !n.EnableIPv6 || len(n.IPAM.Config) != 2 {
						t.Fatalf("unexpected create body: %+v", n)
					}
					n.Scope = "local"
					n.ID = restoredID
					responseID := restoredID
					if creates == 1 {
						responseID, n.ID = candidateID, candidateID
						switch failure {
						case "create rejected":
							return dockerResponse(409, nil), nil
						case "same name different owner":
							n.ID = otherID
						case "candidate acquired endpoint":
							n.Containers = map[string]json.RawMessage{"other": []byte("{}")}
							fallthrough
						case "wrong readback":
							n.Internal = !n.Internal
						}
					}
					active = &n
					return dockerResponse(201, map[string]string{"Id": responseID}), nil
				default:
					t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
					return nil, nil
				}
			})
			v, err := d.NetworkVersion(t.Context(), "demo", action)
			if err != nil {
				t.Fatal(err)
			}
			desired := catalog.DockerBridgeConfig{Subnet: "10.90.0.0/24", Gateway: "10.90.0.1", IPv6Subnet: "fd45:35::/64", IPv6Gateway: "fd45:35::f"}
			grant := WithGrant(t.Context(), action, []string{"network:demo"})
			if ref, err := d.ChangeNetwork(grant, action, "demo", desired, v); err == nil || ref.Ref != "" {
				t.Fatalf("reported success despite %s: %+v, %v", failure, ref, err)
			}
			if failure == "same name different owner" || failure == "candidate acquired endpoint" {
				wantID := otherID
				if failure == "candidate acquired endpoint" {
					wantID = candidateID
				}
				if creates != 1 || !slices.Equal(removed, []string{old.ID}) || active == nil || active.ID != wantID {
					t.Fatalf("replaced competing network or active endpoint: creates %d, removed %v, active %+v", creates, removed, active)
				}
				return
			}
			wantRemoved := []string{old.ID}
			if failure == "wrong readback" {
				wantRemoved = append(wantRemoved, candidateID)
			}
			if creates != 2 || !slices.Equal(removed, wantRemoved) || active == nil || active.ID != restoredID || active.Internal != old.Internal {
				t.Fatalf("rollback created %d, removed %v, active %+v", creates, removed, active)
			}
			// The create request may reorder IPAM entries, but it must restore
			// both original prefixes and their non-default gateway selections.
			gateways := map[string]string{}
			for _, p := range active.IPAM.Config {
				gateways[p.Subnet] = p.Gateway
			}
			if !reflect.DeepEqual(gateways, map[string]string{"fd45:34::/64": "fd45:34::7", "10.89.0.0/24": "10.89.0.9"}) {
				t.Fatalf("restored the wrong IPAM: %v", gateways)
			}
		})
	}
}

func TestDockerDualStackNetworkIsolation(t *testing.T) {
	const action = "docker.network.update"
	initial := inspectedDualStack(t)
	active := &initial
	creations := 0
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/networks/demo":
			if active == nil {
				return dockerResponse(404, nil), nil
			}
			return dockerResponse(200, active), nil
		case r.Method == "DELETE" && active != nil && r.URL.Path == "/networks/"+active.ID:
			active = nil
			return dockerResponse(204, nil), nil
		case r.Method == "POST" && active == nil && r.URL.Path == "/networks/create":
			var n engineNetwork
			if err := json.NewDecoder(r.Body).Decode(&n); err != nil {
				t.Fatal(err)
			}
			creations++
			n.ID = fmt.Sprintf("%064x", creations)
			n.Scope = "local"
			active = &n
			return dockerResponse(201, map[string]string{"Id": n.ID}), nil
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
			return nil, nil
		}
	})
	grant := WithGrant(t.Context(), action, []string{"network:demo"})
	for _, step := range []struct {
		name                    string
		fields                  catalog.M
		internal, v6, unchanged bool
	}{
		{"unchanged", catalog.M{}, true, true, true},
		{"disable IPv6", catalog.M{"ipv6_enabled": false}, true, false, false},
		{"enable IPv6", catalog.M{"ipv6_subnet": "fd45:34::/64", "ipv6_gateway": "fd45:34::7"}, true, true, false},
		{"disable isolation", catalog.M{"internal": false}, false, true, false},
		{"retain external bridge", catalog.M{}, false, true, true},
		{"enable isolation", catalog.M{"internal": true}, true, true, false},
	} {
		oldID := active.ID
		version, err := d.NetworkVersion(grant, "demo", action)
		if err != nil {
			t.Fatal(err)
		}
		step.fields["subnet"] = "10.89.0.0/24"
		step.fields["gateway"] = "10.89.0.9"
		change := catalog.DockerBridgeConfigFromInput(step.fields)
		ref, err := d.ChangeNetwork(grant, action, "demo", change, version)
		if err != nil || active == nil || ref.Ref != active.ID || (ref.Ref == oldID) != step.unchanged ||
			active.Internal != step.internal || active.EnableIPv6 != step.v6 {
			t.Fatalf("%s: reference %v, bridge %+v, error %v", step.name, ref, active, err)
		}
	}
}

func TestDockerDualStackNetworkGuards(t *testing.T) {
	const action = "docker.network.update"
	ctx := t.Context()
	n := inspectedDualStack(t)
	reads := 0
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.Path != "/networks/demo" {
			t.Fatalf("unsafe %s %s", r.Method, r.URL.Path)
		}
		reads++
		return dockerResponse(200, n), nil
	})
	v, err := d.NetworkVersion(ctx, "demo", action)
	if err != nil {
		t.Fatal(err)
	}
	desired := catalog.DockerBridgeConfig{Subnet: "10.99.0.0/24", Gateway: "10.99.0.1"}
	for _, scope := range []struct{ action, key string }{{action, "network:sibling"}, {"docker.network.delete", "network:demo"}} {
		grant := WithGrant(ctx, scope.action, []string{scope.key})
		if _, err := d.ChangeNetwork(grant, action, "demo", desired, v); !errors.Is(err, ErrNotApplied) || reads != 1 {
			t.Fatal("wrong grant reached Engine", err, reads)
		}
	}
	grant := WithGrant(ctx, action, []string{"network:demo"})
	for _, mutate := range []func(*engineNetwork){
		func(n *engineNetwork) { n.IPAM.Config[0].Gateway = "fd45:34::2" },
		func(n *engineNetwork) { n.Containers = map[string]json.RawMessage{"member": []byte("{}")} },
	} {
		n = inspectedDualStack(t)
		mutate(&n)
		if _, err := d.ChangeNetwork(grant, action, "demo", desired, v); !errors.Is(err, ErrNotApplied) {
			t.Fatal("stale generation accepted", err)
		}
	}
	for name, mutate := range map[string]func(*engineNetwork){
		"IP range": func(n *engineNetwork) { n.IPAM.Config[0].IPRange = "fd45:34::/72" },
		"address reservations": func(n *engineNetwork) {
			n.IPAM.Config[0].AuxiliaryAddresses = map[string]string{"occupied": "fd45:34::3"}
		},
		"configuration source":      func(n *engineNetwork) { n.ConfigFrom.Network = "external" },
		"custom driver options":     func(n *engineNetwork) { n.Options = map[string]string{"com.docker.network.bridge.name": "br-special"} },
		"duplicate family":          func(n *engineNetwork) { n.IPAM.Config = append(n.IPAM.Config, n.IPAM.Config[0]) },
		"disabled IPv4":             func(n *engineNetwork) { disabled := false; n.EnableIPv4 = &disabled },
		"missing IPv6 gateway":      func(n *engineNetwork) { n.IPAM.Config[0].Gateway = "" },
		"disabled IPv6 with prefix": func(n *engineNetwork) { n.EnableIPv6 = false },
	} {
		t.Run(name, func(t *testing.T) {
			n = inspectedDualStack(t)
			mutate(&n)
			if version, err := d.NetworkVersion(ctx, "demo", action); err == nil || version != "" {
				t.Fatal("unsupported bridge approved", version, err)
			}
			if _, err := d.ChangeNetwork(grant, action, "demo", desired, v); !errors.Is(err, ErrNotApplied) {
				t.Fatal("unsupported bridge mutated", err)
			}
		})
	}
}

func TestDockerDualStackNetworkAutomaticIPAM(t *testing.T) {
	const action = "docker.network.create"
	for _, explicitSubnet := range []bool{true, false} {
		name := "automatic prefix and gateway"
		if explicitSubnet {
			name = "automatic gateway"
		}
		t.Run(name, func(t *testing.T) {
			enabled := true
			desired := catalog.DockerBridgeConfig{Subnet: "10.89.0.0/24", Gateway: "10.89.0.9", Internal: &enabled, IPv6Enabled: &enabled}
			if explicitSubnet {
				desired.IPv6Subnet = "fd45:34::/64"
			}
			observation := inspectedDualStack(t)
			created := false
			d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
				switch r.Method + " " + r.URL.Path {
				case "GET /networks/demo":
					if !created {
						return dockerResponse(404, nil), nil
					}
					return dockerResponse(200, observation), nil
				case "POST /networks/create":
					var body struct {
						EnableIPv6 bool
						IPAM       struct{ Config []map[string]string }
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					want := []map[string]string{{"Subnet": desired.Subnet, "Gateway": desired.Gateway}}
					if explicitSubnet {
						want = append(want, map[string]string{"Subnet": desired.IPv6Subnet})
					}
					if created || !body.EnableIPv6 || !reflect.DeepEqual(body.IPAM.Config, want) {
						t.Fatal("automatic field sent explicitly or wrong pools", body)
					}
					created = true
					return dockerResponse(201, map[string]string{"Id": observation.ID}), nil
				default:
					t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
					return nil, nil
				}
			})
			grant := WithGrant(t.Context(), action, []string{"network:demo"})
			v, err := d.NetworkVersion(grant, "demo", action)
			if err != nil {
				t.Fatal(err)
			}
			ref, err := d.ChangeNetwork(grant, action, "demo", desired, v)
			if err != nil || ref.Ref != observation.ID {
				t.Fatal("automatic IPAM readback", ref, err)
			}
		})
	}
}
