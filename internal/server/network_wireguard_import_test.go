package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func init() {
	domainWorkflowTests["network.wireguard.tunnel.import"] = testNetworkWireGuardImport
}
func testNetworkWireGuardImport(t *testing.T) {
	const id = "network.wireguard.tunnel.import"
	f := setupDomains(t)
	pp, _ := paths(id)
	private := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{23}, 32))
	public := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{51}, 32))
	cfg := "[Interface]\nAddress=10.71.0.1/24\nListenPort=51313\nPrivateKey=" + private + "\n[Peer]\nPublicKey=" + public + "\nAllowedIPs=10.71.0.2/32\n"
	f.state.Tokens[0].Actions = []string{id}
	f.state.Tokens[0].Targets = []string{"tunnel:wg3"}
	f.save()
	check(t, f.req("POST", "/credentials", f.admin, "", M{"action": id, "target": "tunnel:wg4", "secret": cfg}), 403)
	cred := check(t, f.req("POST", "/credentials", f.admin, "", M{"action": id, "target": "tunnel:wg3", "secret": cfg}), 200)["ref"]
	in := M{"target": "wg3", "credential_ref": cred}
	check(t, f.req("POST", pp, f.admin, "", M{"action": id, "input": M{"target": "wg4", "credential_ref": cred}}), 403)
	check(t, f.req("POST", pp, f.admin, "", M{"action": id, "input": M{"target": "wg3", "config": cfg}}), 422)
	if len(f.model.Calls) != 0 {
		t.Fatal("invalid import reached backend")
	}
	p := f.domainPlan(id, in)
	run := f.domainApply(id, in, p, "import")
	if run["status"] != "succeeded" || f.model.NetworkConfig["tunnel:wg3.address"] != "10.71.0.1/24" || f.model.NetworkConfig["tunnel:wg3.peer."+public] != "10.71.0.2/32" {
		t.Fatal("missing imported tunnel or peer")
	}
	if replay := f.domainApply(id, in, p, "import"); !reflect.DeepEqual(run, replay) || f.model.Calls["changeWireGuard"] != 1 {
		t.Fatal("duplicate tunnel import")
	}
	rcpt := f.req("GET", "/runs/by-request/import", f.admin, "", nil)
	stored, _ := json.Marshal(f.model.NetworkConfig)
	if rcpt.Code != 200 || strings.Contains(rcpt.Body.String(), private) || bytes.Contains(stored, []byte(private)) {
		t.Fatal("imported private material exposed")
	}
	const remove = "network.wireguard.tunnel.delete"
	removePP, _ := paths(remove)
	confirmation := M{"target": "wg3", "confirm": true}
	check(t, f.req("POST", removePP, f.admin, "", M{"action": remove, "input": confirmation}), 403)
	f.state.Tokens[0].Actions = []string{remove}
	f.save()
	f.model.NetworkConfig["tunnel:wg30.address"] = "10.73.0.1/24"
	p = f.domainPlan(remove, confirmation)
	run = f.domainApply(remove, confirmation, p, "delete-import")
	if run["status"] != "succeeded" || f.model.NetworkConfig["tunnel:wg30.address"] != "10.73.0.1/24" {
		t.Fatal("incorrect imported resource deletion")
	}
	for field := range f.model.NetworkConfig {
		if strings.HasPrefix(field, "tunnel:wg3.") {
			t.Fatal("imported resource retained")
		}
	}
}
