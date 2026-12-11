package server

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
)

func init() {
	for _, tc := range []struct {
		id    string
		input M
	}{
		{"network.routing_rule.add", M{"target": "192.0.2.64/28", "gateway": "192.0.2.1", "metric": 12}},
		{"network.routing_rule.delete", M{"target": "192.0.2.64/28", "gateway": "192.0.2.1", "metric": 12}},
		{"network.smb.service.update", M{"shareSMBEnabled": "yes"}},
		{"network.nfs.service.update", M{"nfs_version": "4", "nfs_threads": "16"}},
		{"network.ftp.service.update", M{"enabled": "yes", "users": "alice"}},
	} {
		domainWorkflowTests[tc.id] = func(t *testing.T) { checkNetworkWorkflow(t, tc.id, tc.input) }
	}
}
func checkNetworkWorkflow(t *testing.T, id string, in M) {
	t.Helper()
	f := setupDomains(t)
	if id == "network.routing_rule.delete" {
		f.model.RouteTable = append(f.model.RouteTable, json.RawMessage(`{"dst":"192.0.2.64/28","gateway":"192.0.2.1","dev":"eth0","metric":12,"protocol":"static"}`))
	}
	planPath, actionPath := paths(id)
	wrongTarget := "route:198.51.100.0/24"
	f.state.Tokens[0].Targets = []string{wrongTarget}
	f.save()
	check(t, f.req("POST", planPath, f.admin, "", M{"action": id, "input": in}), 403)
	if len(f.model.Calls) != 0 {
		t.Fatal("unauthorized network preflight reached adapter")
	}
	f.state.Tokens[0].Targets = nil
	f.save()
	invalid := maps.Clone(in)
	invalid["unlisted"] = "x"
	check(t, f.req("POST", planPath, f.admin, "", M{"action": id, "input": invalid}), 422)
	check(t, f.req("POST", actionPath, f.admin, "network-test", M{"input": in}), 409)
	plan := f.domainPlan(id, in)
	got := f.domainApply(id, in, plan, "network-test")
	if got["status"] != "succeeded" {
		t.Fatalf("%s status %v", id, got["status"])
	}
	if retry := f.domainApply(id, in, plan, "network-test"); !reflect.DeepEqual(retry, got) {
		t.Fatal("receipt changed")
	}
	switch id {
	case "network.routing_rule.add", "network.routing_rule.delete":
		found := 0
		for _, b := range f.model.RouteTable {
			var row map[string]any
			if err := json.Unmarshal(b, &row); err != nil {
				t.Fatal(err)
			}
			if row["dst"] == in["target"] && row["gateway"] == in["gateway"] && row["metric"] == float64(12) {
				found++
			}
		}
		if id == "network.routing_rule.add" && found != 1 || id == "network.routing_rule.delete" && found != 0 || f.model.Calls["changeRoute"] != 1 {
			t.Fatal("incorrect runtime route table")
		}
	default:
		for k, v := range in {
			if f.model.NetworkConfig[id+"."+k] != v {
				t.Fatal("incorrect stored service setting", k)
			}
		}
		if f.model.Calls["updateService"] != 1 {
			t.Fatal("service changed repeatedly")
		}
	}
}

func TestRouteInputAndGeneration(t *testing.T) {
	f := setupDomains(t)
	const id = "network.routing_rule.add"
	path, _ := paths(id)
	for _, in := range []M{
		{"target": "0.0.0.0/0", "interface": "eth0", "metric": 1},
		{"target": "192.0.2.1/24", "interface": "eth0", "metric": 2},
		{"target": "203.0.113.0/24", "gateway": "2001:db8::1", "metric": 2},
		{"target": "203.0.113.0/24", "gateway": "192.0.2.1", "interface": "eth0", "metric": 2},
	} {
		check(t, f.req("POST", path, f.admin, "", M{"action": id, "input": in}), 422)
	}
	if len(f.model.Calls) != 0 {
		t.Fatal("invalid route reached backend")
	}
	in := M{"target": "203.0.113.0/24", "gateway": "192.0.2.1", "metric": 2}
	plan := f.domainPlan(id, in)
	f.model.RouteTable = append(f.model.RouteTable, json.RawMessage(`{"dst":"203.0.113.0/24","dev":"eth0","metric":2}`))
	_, action := paths(id)
	check(t, f.req("POST", action, f.admin, "moved-route", M{"input": in, "plan": plan}), 409)
	if f.model.Calls["changeRoute"] != 0 {
		t.Fatal("stale route changed")
	}
}

var _ adapters.Network = adapters.NativeNetwork{}

func init() {
	const readID = "network.interface_rules.get"
	const writeID = "network.interface_rules.update"
	domainWorkflowTests[readID] = func(t *testing.T) {
		f := setupDomains(t)
		_, path := paths(readID)
		check(t, f.req("POST", path, "", "", M{"input": M{}}), 401)
		got := check(t, f.req("POST", path, f.admin, "", M{"input": M{}}), 200)["values"].(M)
		if got["boot_id"] == "" {
			t.Fatal("missing boot identity")
		}
	}
	domainWorkflowTests[writeID] = func(t *testing.T) {
		f := setupDomains(t)
		rules := []M{{"interface": "eth0", "mac": "02:00:00:00:00:02"}, {"interface": "eth1", "mac": "02:00:00:00:00:01"}}
		in := M{"rules": rules}
		pp, _ := paths(writeID)
		f.state.Tokens[0].Targets = []string{"share:new"}
		f.save()
		check(t, f.req("POST", pp, f.admin, "", M{"action": writeID, "input": in}), 403)
		if len(f.model.Calls) != 0 {
			t.Fatal("denied operation reached backend")
		}
		f.state.Tokens[0].Targets = nil
		f.save()
		bad := M{"rules": []M{rules[0], rules[0]}}
		check(t, f.req("POST", pp, f.admin, "", M{"action": writeID, "input": bad}), 422)
		plan := f.domainPlan(writeID, in)
		got := f.domainApply(writeID, in, plan, "rules")
		if got["status"] != "succeeded" || f.model.NetworkConfig["saved.eth0"] != rules[0]["mac"] || f.model.NetworkConfig["reboot_required"] != "true" {
			t.Fatal("rule readback failed")
		}
	}
}

func init() {
	const install = "network.tailscale.install"
	domainWorkflowTests[install] = func(t *testing.T) {
		f := setupDomains(t)
		in := M{}
		pp, _ := paths(install)
		f.state.Tokens[0].Targets = []string{"share:new"}
		f.save()
		check(t, f.req("POST", pp, f.admin, "", M{"action": install, "input": in}), 403)
		if len(f.model.Calls) != 0 {
			t.Fatal("denied plugin install reached backend")
		}
		f.state.Tokens[0].Targets = nil
		f.save()
		p := f.domainPlan(install, in)
		got := f.domainApply(install, in, p, "ts")
		if got["status"] != "succeeded" || !f.model.Installed["tailscale"] {
			t.Fatal("not registered")
		}
		f.domainApply(install, in, p, "ts")
		if f.model.Calls["installTailscale"] != 1 {
			t.Fatal("duplicate plugin install")
		}
	}
	const cert = "network.tls_certificate.update"
	domainWorkflowTests[cert] = func(t *testing.T) {
		f := setupDomains(t)
		fixture := httptest.NewTLSServer(http.NotFoundHandler())
		defer fixture.Close()
		pair := fixture.TLS.Certificates[0]
		key, e := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
		if e != nil {
			t.Fatal(e)
		}
		secret := string(append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...))
		ref := check(t, f.req("POST", "/credentials", f.admin, "", M{"target": "host", "action": cert, "secret": secret}), 200)
		in := M{"credential_ref": ref["ref"]}
		pp, _ := paths(cert)
		f.state.Tokens[0].Targets = []string{"user:alice"}
		f.save()
		check(t, f.req("POST", pp, f.admin, "", M{"action": cert, "input": in}), 403)
		if len(f.model.Calls) != 0 {
			t.Fatal("denied TLS update reached backend")
		}
		f.state.Tokens[0].Targets = nil
		f.save()
		got := f.domainApply(cert, in, f.domainPlan(cert, in), "tls")
		if got["status"] != "succeeded" || f.model.NetworkConfig["tls.fingerprint"] == "" {
			t.Fatal("missing digest")
		}
		receipt := f.req("GET", "/runs/by-request/tls", f.admin, "", nil)
		if receipt.Code != 200 || strings.Contains(receipt.Body.String(), "PRIVATE KEY") {
			t.Fatal("invalid TLS receipt")
		}
		other := f.domainApply(cert, in, f.domainPlan(cert, in), "tls-reused")
		if other["status"] != "failed" || f.model.Calls["updateCertificate"] != 1 {
			t.Fatal("credential reusable")
		}
	}
}
func init() {
	const id = "network.ssh.update"
	domainWorkflowTests[id] = func(t *testing.T) {
		f := setupDomains(t)
		in := M{"enabled": true, "port": 2222}
		pp, _ := paths(id)
		f.state.Tokens[0].Targets = []string{"user:alice"}
		f.save()
		check(t, f.req("POST", pp, f.admin, "", M{"action": id, "input": in}), 403)
		if len(f.model.Calls) != 0 {
			t.Fatal("denied SSH change reached backend")
		}
		f.state.Tokens[0].Targets = nil
		f.save()
		check(t, f.req("POST", pp, f.admin, "", M{"action": id, "input": M{"enabled": true, "port": 70000}}), 422)
		p := f.domainPlan(id, in)
		got := f.domainApply(id, in, p, "ssh")
		if got["status"] != "succeeded" || f.model.NetworkConfig["ssh.port"] != "2222" {
			t.Fatal("missing applied SSH setting")
		}
		f.domainApply(id, in, p, "ssh")
		if f.model.Calls["updateSSH"] != 1 {
			t.Fatal("duplicate SSH change")
		}
	}
}
func TestNetworkRoutePreventsLosingActiveClient(t *testing.T) {
	f := setupDomains(t)
	// httptest.NewRequest uses the RFC 5737 client 192.0.2.1.
	const id = "network.routing_rule.delete"
	pp, _ := paths(id)
	check(t, f.req("POST", pp, f.admin, "", M{"action": id, "input": M{"target": "192.0.2.0/28", "interface": "eth0", "metric": 10}}), 409)
	if len(f.model.Calls) != 0 {
		t.Fatal("route through client reached backend")
	}
}
func init() {
	const id = "network.outgoing_proxy.update"
	domainWorkflowTests[id] = func(t *testing.T) {
		f := setupDomains(t)
		in := M{"slot": 1, "url": "http://proxy.test:3128", "name": "Fixture"}
		pp, _ := paths(id)
		f.state.Tokens[0].Targets = []string{"user:alice"}
		f.save()
		check(t, f.req("POST", pp, f.admin, "", M{"action": id, "input": in}), 403)
		f.state.Tokens[0].Targets = nil
		f.save()
		for _, bad := range []M{{"slot": 0, "name": "a"}, {"slot": -1, "active": "0"}, {"slot": 1, "url": "http://usr:pass@example.test:3080"}} {
			check(t, f.req("POST", pp, f.admin, "", M{"action": id, "input": bad}), 422)
		}
		if len(f.model.Calls) != 0 {
			t.Fatal("invalid proxy request reached backend")
		}
		p := f.domainPlan(id, in)
		got := f.domainApply(id, in, p, "proxy")
		if got["status"] != "succeeded" || f.model.NetworkConfig["proxy.1.url"] != in["url"] {
			t.Fatal("missing proxy settings")
		}
		f.domainApply(id, in, p, "proxy")
		if f.model.Calls["updateProxy"] != 1 {
			t.Fatal("duplicate proxy change")
		}
	}
}
func init() {
	const id = "network.wireless.update"
	domainWorkflowTests[id] = func(t *testing.T) {
		f := setupDomains(t)
		f.model.Versions["interface:wlan0"] = "physical"
		in := M{"target": "wlan0", "region": "auto", "enabled": true, "ssid": "Lab WLAN"}
		pp, _ := paths(id)
		f.state.Tokens[0].Targets = []string{"interface:eth0"}
		f.save()
		check(t, f.req("POST", pp, f.admin, "", M{"action": id, "input": in}), 403)
		if len(f.model.Calls) != 0 {
			t.Fatal("sibling grant reached backend")
		}
		f.state.Tokens[0].Targets = []string{"interface:wlan0"}
		f.save()
		p := f.domainPlan(id, in)
		got := f.domainApply(id, in, p, "wireless")
		if got["status"] != "succeeded" || f.model.NetworkConfig["interface:wlan0.ssid"] != "Lab WLAN" {
			t.Fatal("incorrect association")
		}
		f.domainApply(id, in, p, "wireless")
		if f.model.Calls["updateWireless"] != 1 {
			t.Fatal("duplicate radio change")
		}
	}
}
func init() {
	for _, id := range []string{"network.smb.ad.join", "network.smb.ad.leave"} {
		domainWorkflowTests[id] = func(t *testing.T) {
			f := setupDomains(t)
			if id == "network.smb.ad.leave" {
				f.model.NetworkConfig["AD.member"] = "lab.test"
			}
			secret := "fixture-ad-value"
			cred := check(t, f.req("POST", "/credentials", f.admin, "", M{"action": id, "target": "host", "secret": secret}), 200)
			in := M{"realm": "lab.test", "account": "operator", "credential_ref": cred["ref"]}
			pp, _ := paths(id)
			f.state.Tokens[0].Targets = []string{"user:alice"}
			f.save()
			check(t, f.req("POST", pp, f.admin, "", M{"action": id, "input": in}), 403)
			if len(f.model.Calls) != 0 {
				t.Fatal("unauthorized membership operation reached backend")
			}
			f.state.Tokens[0].Targets = nil
			f.save()
			plan := f.domainPlan(id, in)
			got := f.domainApply(id, in, plan, "ad")
			if got["status"] != "succeeded" || (f.model.NetworkConfig["AD.member"] == "lab.test") != (id == "network.smb.ad.join") {
				t.Fatal("incorrect membership")
			}
			values := got["results"].([]any)[0].(M)["evidence"].(M)["values"].(M)
			if id == "network.smb.ad.join" && (values["machine_account"] != "joined" || values["webui_state"] != "joined") ||
				id == "network.smb.ad.leave" && (values["machine_account"] != "removed" || values["webui_state"] != "not_joined") {
				t.Fatal("missing member or WebUI evidence")
			}
			if retry := f.domainApply(id, in, plan, "ad"); retry["id"] != got["id"] || f.model.Calls["changeAD"] != 1 {
				t.Fatal("duplicate AD write")
			}
			if strings.Contains(f.req("GET", "/runs/by-request/ad", f.admin, "", nil).Body.String(), secret) {
				t.Fatal("credential in receipt")
			}
		}
	}
}
