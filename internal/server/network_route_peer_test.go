package server

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestNetworkRouteReplayAfterPeerChange(t *testing.T) {
	f := setupDomains(t)
	const id = "network.routing_rule.add"
	in := M{"target": "203.0.113.0/24", "interface": "eth1", "metric": 17}
	p := f.domainPlan(id, in)
	_, path := paths(id)
	body, _ := json.Marshal(M{"plan": p, "input": in})
	fromChangedPeer := func(key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", base+path, bytes.NewReader(body))
		r.RemoteAddr = "203.0.113.5:36335"
		r.Header.Set("Authorization", "Bearer "+f.admin)
		r.Header.Set("Idempotency-Key", key)
		r.Header.Set("X-Forwarded-For", "198.51.100.34")
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, r)
		return w
	}
	check(t, fromChangedPeer("before"), 409)
	if f.model.Calls["changeRoute"] != 0 {
		t.Fatal("route covering new transport peer dispatched")
	}
	got := f.domainApply(id, in, p, "route-accepted")
	if replay := check(t, fromChangedPeer("route-accepted"), 200); !reflect.DeepEqual(got, replay) || f.model.Calls["changeRoute"] != 1 {
		t.Fatal("recorded outcome unavailable after the transport path changed")
	}
}

func TestNetworkDefaultRouteScope(t *testing.T) {
	f := setupDomains(t)
	const add = "network.routing_rule.add"
	pp, _ := paths(add)
	for _, in := range []M{
		{"target": "::/0", "gateway": "fe80::1", "metric": 10},
		{"target": "0.0.0.0/0", "gateway": "127.0.0.1", "metric": 10},
		{"target": "0.0.0.0/0", "gateway": "255.255.255.255", "metric": 10},
	} {
		check(t, f.req("POST", pp, f.admin, "", M{"action": add, "input": in}), 422)
	}
	in := M{"target": "::/0", "gateway": "fe80::1", "interface": "eth1", "metric": 10}
	f.state.Tokens[0].Targets = []string{"route:0.0.0.0/0"}
	f.save()
	check(t, f.req("POST", pp, f.admin, "", M{"action": add, "input": in}), 403)
	f.state.Tokens[0].Targets = []string{"route:::/0"}
	f.save()
	for _, op := range []string{"add", "delete"} {
		id := "network.routing_rule." + op
		p := f.domainPlan(id, in)
		r := f.domainApply(id, in, p, op)
		if r["status"] != "succeeded" {
			t.Fatal("missing default route round-trip")
		}
	}
}
