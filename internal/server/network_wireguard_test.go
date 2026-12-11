package server

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func init() {
	pub := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{42}, 32))
	for _, tc := range []struct {
		id string
		in M
	}{
		{"network.wireguard.tunnel.create", M{"target": "wg3", "address": "10.72.0.1/24", "listen_port": 51821}},
		{"network.wireguard.tunnel.update", M{"target": "wg3", "listen_port": 51822}},
		{"network.wireguard.tunnel.delete", M{"target": "wg3", "confirm": true}},
		{"network.wireguard.peer.add", M{"target": "wg3", "public_key": pub, "allowed_ip": "10.72.0.2/32"}},
		{"network.wireguard.peer.delete", M{"target": "wg3", "public_key": pub, "allowed_ip": "10.72.0.2/32"}},
	} {
		domainWorkflowTests[tc.id] = func(t *testing.T) {
			f := setupDomains(t)
			key := "tunnel:wg3"
			if tc.id != "network.wireguard.tunnel.create" {
				f.model.Versions[key] = "present"
			}
			if tc.id == "network.wireguard.peer.delete" {
				f.model.NetworkConfig[key+".peer."+pub] = "10.72.0.2/32"
			}
			pp, _ := paths(tc.id)
			f.state.Tokens[0].Targets = []string{"tunnel:wg1"}
			f.save()
			check(t, f.req("POST", pp, f.admin, "", M{"action": tc.id, "input": tc.in}), 403)
			if len(f.model.Calls) != 0 {
				t.Fatal("sibling tunnel reached backend")
			}
			f.state.Tokens[0].Targets = []string{key}
			f.save()
			p := f.domainPlan(tc.id, tc.in)
			got := f.domainApply(tc.id, tc.in, p, "wg")
			if got["status"] != "succeeded" {
				t.Fatal("missing WireGuard receipt")
			}
			switch tc.id {
			case "network.wireguard.tunnel.create":
				if f.model.NetworkConfig[key+".address"] != tc.in["address"] {
					t.Fatal("saved wrong address")
				}
			case "network.wireguard.tunnel.update":
				if f.model.NetworkConfig[key+".port"] != "51822" {
					t.Fatal("port unchanged")
				}
			case "network.wireguard.tunnel.delete":
				if f.model.Versions[key] != "" {
					t.Fatal("tunnel retained")
				}
			case "network.wireguard.peer.add":
				if f.model.NetworkConfig[key+".peer."+pub] != "10.72.0.2/32" {
					t.Fatal("peer not added")
				}
			case "network.wireguard.peer.delete":
				if f.model.NetworkConfig[key+".peer."+pub] != "" {
					t.Fatal("peer retained")
				}
			}
			f.domainApply(tc.id, tc.in, p, "wg")
			if f.model.Calls["changeWireGuard"] != 1 {
				t.Fatal("duplicate changes")
			}
		}
	}
}
