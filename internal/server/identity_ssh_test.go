package server

import (
	"github.com/lrvy/unraid-cli/internal/disk"
	"testing"
)

func init() {
	domainWorkflowTests["identity.ssh_keys.get"] = func(t *testing.T) {
		f := setupDomains(t)
		_, p := paths("identity.ssh_keys.get")
		in := M{"input": M{"target": "root"}}
		f.state.Tokens[0].Targets = []string{"user:other"}
		f.save()
		check(t, f.req("POST", p, f.admin, "", in), 403)
		f.state.Tokens[0].Targets = []string{"user:root"}
		f.save()
		got := check(t, f.req("POST", p, f.admin, "", in), 200)
		if len(got["items"].([]any)) != 0 {
			t.Fatal("unexpected keys")
		}
	}
	domainWorkflowTests["identity.ssh_keys.update"] = func(t *testing.T) {
		f := setupDomains(t)
		const a = "identity.ssh_keys.update"
		input := "# empty fixture replacement\n"
		digest := disk.Hash([]byte(input))
		ref := check(t, f.req("POST", "/credentials", f.admin, "", M{"target": "user:root", "action": a, "secret": input}), 200)
		in := M{"target": "root", "credential_ref": ref["ref"], "sha256": digest, "clear": true}
		pre, _ := paths(a)
		f.state.Tokens[0].Targets = []string{"user:root"}
		f.save()
		check(t, f.req("POST", pre, f.admin, "", M{"action": a, "input": in}), 403)
		if f.model.Calls["setSSHKeys"] != 0 {
			t.Fatal("keyset grant not enforced")
		}
		f.state.Tokens[0].Targets = append(f.state.Tokens[0].Targets, "ssh_keyset:"+digest)
		f.save()
		r := f.domainApply(a, in, f.domainPlan(a, in), "keyset")
		if r["status"] != "succeeded" || f.model.Versions["ssh-keys"] != digest {
			t.Fatal("wrong simulated keyset")
		}
	}
}
