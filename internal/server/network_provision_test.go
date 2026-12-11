package server

import (
	"reflect"
	"testing"
)

func init() {
	domainWorkflowTests["network.tls_certificate.provision"] = testNetworkCertificateProvision
}

func testNetworkCertificateProvision(t *testing.T) {
	const id = "network.tls_certificate.provision"
	f := setupDomains(t)
	pp, action := paths(id)
	in := M{}
	f.state.Tokens[0].Actions = []string{"network.tls_certificate.update"}
	f.save()
	check(t, f.req("POST", pp, f.admin, "", M{"action": id, "input": in}), 403)
	f.state.Tokens[0].Actions = []string{id}
	f.state.Tokens[0].Targets = []string{"interface:eth1"}
	f.save()
	check(t, f.req("POST", pp, f.admin, "", M{"action": id, "input": in}), 403)
	if len(f.model.Calls) != 0 {
		t.Fatal("unauthorized certificate provisioning reached the adapter")
	}
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	check(t, f.req("POST", pp, f.admin, "", M{"action": id, "input": M{"provider": "elsewhere.invalid"}}), 422)
	check(t, f.req("POST", action, f.admin, "provision-cert", M{"input": in}), 409)
	plan := f.domainPlan(id, in)
	run := f.domainApply(id, in, plan, "provision-cert")
	if run["status"] != "succeeded" || f.model.NetworkConfig["tls.official.fingerprint"] == "" {
		t.Fatal("missing certificate provisioning readback")
	}
	if replay := f.domainApply(id, in, plan, "provision-cert"); !reflect.DeepEqual(run, replay) || f.model.Calls["provisionCertificate"] != 1 {
		t.Fatal("certificate requested more than once")
	}
}
