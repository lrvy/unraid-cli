package server

import (
	"strings"
	"testing"
)

func init() {
	for _, id := range []string{managementUpdate, managementConfirm} {
		domainWorkflowTests[id] = func(t *testing.T) {
			f := setupDomains(t)
			proof := strings.Repeat("9f", 32)
			f.model.ManagementClientProof = proof
			in := M{"PORT": "8080", "public_origin": "http://example.test:8080"}
			p, _ := paths(managementUpdate)
			f.state.Tokens[0].Targets = []string{"share:sample"}
			f.save()
			check(t, f.req("POST", p, f.admin, "", M{"action": managementUpdate, "input": in}), 403)
			if len(f.model.Calls) != 0 {
				t.Fatal("unauthorized management action reached backend")
			}
			f.state.Tokens[0].Targets = nil
			f.save()
			plan := f.domainPlan(managementUpdate, in)
			stage := f.domainApply(managementUpdate, in, plan, "management-update")
			if stage["status"] != "pending" {
				t.Fatal("expected pending management confirmation")
			}
			evidence := stage["results"].([]any)[0].(M)["evidence"].(M)
			stageID := stage["id"].(string)
			if evidence["client_confirmed"] != false || evidence["configuration_saved"] != true || evidence["service_listening"] != true || !strings.Contains(evidence["verification_url"].(string), stageID) {
				t.Fatal("incorrect stage evidence")
			}
			read := func() M { return check(t, f.req("GET", "/runs/by-request/management-update", f.admin, "", nil), 200) }
			if read()["status"] != "pending" {
				t.Fatal("unconfirmed runs must remain pending")
			}
			if id == managementUpdate {
				f.domainApply(managementUpdate, in, plan, "management-update")
				if f.model.Calls["stageManagement"] != 1 {
					t.Fatal("duplicate native dispatch")
				}
				return
			}
			confirm := func(secret, key string) M {
				cref := check(t, f.req("POST", "/credentials", f.admin, "", M{"action": managementConfirm, "target": "host", "secret": secret}), 200)["ref"]
				in := M{"stage_id": stageID, "credential_ref": cref}
				return f.domainApply(managementConfirm, in, f.domainPlan(managementConfirm, in), key)
			}
			if confirm("incorrect", "wrong")["status"] != "failed" || read()["status"] != "pending" {
				t.Fatal("incorrect proof changed outcome")
			}
			if confirm(proof, "correct")["status"] != "succeeded" {
				t.Fatal("correct proof rejected")
			}
			if read()["status"] != "succeeded" {
				t.Fatal("original management run not reconciled")
			}
			record := f.req("GET", "/runs/by-request/correct", f.admin, "", nil)
			if strings.Contains(record.Body.String(), proof) {
				t.Fatal("proof exposed in receipt")
			}
		}
	}
}
