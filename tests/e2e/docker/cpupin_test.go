//go:build linux && amd64 && integration

package docker_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The Docker Engine ignores an empty CpusetCpus in the update API. The fixture
// therefore starts with an explicit multi-CPU mask that this test can restore.
func testHardwareCPUPin(t *testing.T, s managementSession, stateDir string) {
	requireAcceptanceGuest(t)
	if !containerID.MatchString(s.target) || !containerID.MatchString(s.sibling) || s.target == s.sibling {
		t.Fatal("CPU pinning requires the two original fixture IDs")
	}
	type observation struct {
		ID, Name, Label, Status, Started, Mask string
		PID                                    int
		Effective                              string
	}
	observe := func(id, name string) observation {
		t.Helper()
		format := `{"id":{{json .Id}},"name":{{json .Name}},"label":{{json (index .Config.Labels "` + acceptanceLabel + `")}},"status":{{json .State.Status}},"started":{{json .State.StartedAt}},"pid":{{.State.Pid}},"mask":{{json .HostConfig.CpusetCpus}}}`
		var v observation
		mustLive(t, json.Unmarshal([]byte(s.docker(t, "container", "inspect", "--format", format, id)), &v))
		if v.ID != id || v.Name != "/"+name || v.Label != "docker" || v.Status != "running" || v.PID < 1 || v.Started == "" {
			t.Fatalf("CPU pin fixture identity or running state changed: %+v", v)
		}
		groups, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", v.PID))
		mustLive(t, err)
		for line := range strings.SplitSeq(string(groups), "\n") {
			group, ok := strings.CutPrefix(line, "0::")
			if !ok {
				continue
			}
			if !filepath.IsAbs(group) || filepath.Clean(group) != group || filepath.Base(group) != id {
				t.Fatalf("unexpected fixture cgroup: %q", group)
			}
			data, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", group, "cpuset.cpus.effective"))
			mustLive(t, err)
			v.Effective = strings.TrimSpace(string(data))
		}
		if v.Effective == "" {
			t.Fatal("fixture is missing its cgroup v2 effective CPU mask")
		}
		return v
	}
	before := observe(s.target, targetName)
	other := observe(s.sibling, siblingName)
	if before.Mask == "" || before.Mask != before.Effective {
		t.Fatalf("seed the disposable target with an explicit effective CPU mask; configured=%q effective=%q", before.Mask, before.Effective)
	}
	// An effective kernel mask is sorted and canonical. Its first value is an
	// available guest CPU; require another value so narrowing proves a change.
	firstSpan, _, _ := strings.Cut(before.Effective, ",")
	cpu, _, _ := strings.Cut(firstSpan, "-")
	n, err := strconv.Atoi(cpu)
	if err != nil || n < 0 || strconv.Itoa(n) != cpu || cpu == before.Effective {
		t.Fatalf("need at least two effective fixture CPUs, got %q", before.Effective)
	}
	type localPolicy struct {
		Mode    string
		Domains map[string]string
	}
	policy := func(args ...string) localPolicy {
		t.Helper()
		out, _ := liveCommand(t, []string{"PATH=/bin:/usr/bin"}, 0, liveAgent, append([]string{"--state-dir", stateDir, "policy"}, args...)...)
		var p localPolicy
		mustLive(t, json.Unmarshal(out, &p))
		return p
	}
	initial := policy("get")
	if initial.Mode != "read_write" || initial.Domains["hardware"] != "read_only" || initial.Domains["docker"] != "read_write" {
		t.Fatal("expected the guest's Docker-only write policy")
	}
	t.Cleanup(func() {
		restored := policy("set", "--domain", "hardware=read_only")
		if restored.Mode != initial.Mode || !maps.Equal(restored.Domains, initial.Domains) {
			t.Error("initial local policy was not restored")
		}
	})
	allowed := policy("set", "--domain", "hardware=read_write")
	wantDomains := maps.Clone(initial.Domains)
	wantDomains["hardware"] = "read_write"
	if allowed.Mode != initial.Mode || !maps.Equal(allowed.Domains, wantDomains) {
		t.Fatal("unexpected domain policy change")
	}

	dir := "/boot/config/plugins/dockerMan/templates-user"
	render := func(name, mask string) string {
		return fmt.Sprintf("<Container version=\"2\"><Name>%s</Name><Repository>cli-test-image:local</Repository><CPUset>%s</CPUset><Config Name=\"fixture-marker\"/></Container>\n", name, mask)
	}
	for _, v := range []observation{before, other} {
		name := strings.TrimPrefix(v.Name, "/")
		path := filepath.Join(dir, "my-cpu-acceptance-"+name+".xml")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		mustLive(t, err)
		t.Cleanup(func() {
			if err := os.Remove(path); err != nil {
				t.Error(err)
			}
		})
		_, err = f.WriteString(render(name, v.Mask))
		closeErr := f.Close()
		mustLive(t, err)
		mustLive(t, closeErr)
	}
	checkTemplate := func(name, mask string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "my-cpu-acceptance-"+name+".xml"))
		mustLive(t, err)
		if string(data) != render(name, mask) {
			t.Fatalf("unexpected template content for %s: %q", name, data)
		}
	}
	const action = "hardware.cpu.pinning.update"
	call := s.issue(t, []string{action}, []string{s.target})
	input := func(id, mask string) map[string]any { return map[string]any{"target": id, "cpus": mask} }
	denied := call(t, 2, "hardware.cpu.pinning", "update", input(s.sibling, cpu), true)
	if !bytes.Contains(denied, []byte("HTTP 403")) || observe(s.sibling, siblingName) != other || observe(s.target, targetName) != before {
		t.Fatalf("sibling denial did not preserve fixture state: %s", denied)
	}
	checkTemplate(siblingName, other.Mask)
	checkTemplate(targetName, before.Mask)
	// Undo a partial change even when the tested command fails after dispatch.
	t.Cleanup(func() {
		now := observe(s.target, targetName)
		if now.Mask != before.Mask || now.Effective != before.Effective {
			s.docker(t, "container", "update", "--cpuset-cpus", before.Mask, s.target)
		}
		if got := observe(s.target, targetName); got != before {
			t.Fatalf("target not restored: %+v", got)
		}
	})
	update := func(mask string) {
		t.Helper()
		out := call(t, 0, "hardware.cpu.pinning", "update", input(s.target, mask), true)
		var receipt struct {
			Action, Status string
			Targets        []string
			Results        []struct {
				Target, Status string
				Evidence       struct {
					Target, Saved, Live string
					TemplateManaged     bool `json:"template_managed"`
				}
			}
		}
		mustLive(t, json.Unmarshal(out, &receipt))
		if receipt.Action != action || receipt.Status != "succeeded" || !slices.Equal(receipt.Targets, []string{s.target}) || len(receipt.Results) != 1 {
			t.Fatalf("unexpected pinning receipt: %s", out)
		}
		row := receipt.Results[0]
		if row.Target != s.target || row.Status != "succeeded" || row.Evidence.Target != s.target || row.Evidence.Live != mask || row.Evidence.Saved != mask || !row.Evidence.TemplateManaged {
			t.Fatalf("incomplete CPU pin evidence: %s", out)
		}
		want := before
		want.Mask, want.Effective = mask, mask
		if got := observe(s.target, targetName); got != want {
			t.Fatalf("Engine/kernel CPU mask or fixture identity mismatch: got %+v, want %+v", got, want)
		}
		if got := observe(s.sibling, siblingName); got != other {
			t.Fatalf("sibling changed: %+v", got)
		}
		checkTemplate(targetName, mask)
		checkTemplate(siblingName, other.Mask)
	}
	update(cpu)
	update(before.Mask)
}
