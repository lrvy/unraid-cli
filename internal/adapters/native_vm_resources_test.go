package adapters

import (
	"strings"
	"testing"
)

func TestVMResizePersistentDefinition(t *testing.T) {
	xml := "<domain><name>lab</name><uuid>" + testDomain + "</uuid><memory unit='KiB'>1048576</memory><vcpu current='1'>2</vcpu></domain>"
	for _, tc := range []struct {
		action string
		input  int
		args   []string
		after  string
	}{
		{"vm.memory.update", 2048, []string{"setmaxmem", testDomain, "2048MiB", "--config"}, strings.Replace(xml, "1048576", "2097152", 1)},
		{"vm.vcpu.update", 4, []string{"setvcpus", testDomain, "4", "--maximum", "--config"}, strings.Replace(xml, ">2</vcpu>", ">4</vcpu>", 1)},
	} {
		dump := []string{"dumpxml", testDomain, "--inactive"}
		for _, after := range []string{tc.after, xml, strings.Replace(tc.after, testDomain, otherDomain, 1)} {
			script := []toolReply{vmReply(xml, dump...), vmReply("accepted", tc.args...), vmReply(after, dump...)}
			if after == tc.after {
				script = append(script, vmReply("running", "domstate", testDomain), vmReply(xml, "dumpxml", testDomain))
			}
			n := NativeVMs{tool: mockTool(t, script...)}
			denied := WithGrant(t.Context(), tc.action, []string{"vm:" + otherDomain})
			if _, err := n.Resize(denied, testDomain, tc.action, tc.input); err == nil {
				t.Fatal("accepted sibling grant")
			}
			ctx := WithGrant(t.Context(), tc.action, []string{"vm:" + testDomain})
			got, err := n.Resize(ctx, testDomain, tc.action, tc.input)
			if after == tc.after {
				if err != nil || got.Ref != hash(after) || got.Values["saved_digest"] != hash(after) || got.Values["live_digest"] != hash(xml) || got.Values["live_current_vcpus"] != "1" {
					t.Fatalf("%s did not verify configuration: %v", tc.action, err)
				}
			} else if err == nil || got.Ref != "" {
				t.Fatal("accepted unverified resize")
			}
		}
	}
}
