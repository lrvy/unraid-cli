//go:build linux && amd64 && integration

package docker_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

type inheritedCPUState struct {
	ID, Name, Status, Started, Mask, Mounts string
	PID                                     int
	Group, Local, Effective, Parent         string
}

func observeInheritedCPUs(t *testing.T, s managementSession, id string) inheritedCPUState {
	t.Helper()
	const format = `{"id":{{json .Id}},"name":{{json .Name}},"status":{{json .State.Status}},"started":{{json .State.StartedAt}},"pid":{{.State.Pid}},"mask":{{json .HostConfig.CpusetCpus}}}`
	var st inheritedCPUState
	mustLive(t, json.Unmarshal([]byte(s.docker(t, "container", "inspect", "--format", format, id)), &st))
	if !containerID.MatchString(st.ID) || st.PID < 1 || st.Status != "running" {
		t.Fatal("missing running CPU inheritance fixture")
	}
	st.Mounts = s.docker(t, "container", "inspect", "--format", "{{json .Mounts}}", st.ID)
	group, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", st.PID))
	mustLive(t, err)
	for line := range strings.SplitSeq(string(group), "\n") {
		path, ok := strings.CutPrefix(line, "0::")
		if !ok {
			continue
		}
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Base(path) != st.ID || st.Group != "" {
			t.Fatal("unexpected fixture cgroup")
		}
		st.Group = filepath.Join("/sys/fs/cgroup", path)
	}
	if st.Group == "" {
		t.Fatal("missing unified cgroup")
	}
	read := func(file string) string {
		b, err := os.ReadFile(file)
		mustLive(t, err)
		return strings.TrimSpace(string(b))
	}
	st.Local = read(filepath.Join(st.Group, "cpuset.cpus"))
	st.Effective = read(filepath.Join(st.Group, "cpuset.cpus.effective"))
	st.Parent = read(filepath.Join(filepath.Dir(st.Group), "cpuset.cpus.effective"))
	if st.Effective == "" || st.Parent == "" {
		t.Fatal("cannot observe effective CPU mask")
	}
	return st
}

func testHardwareCPUInherit(t *testing.T, s managementSession, stateDir, base string, trusted []string, client *http.Client) {
	requireAcceptanceGuest(t)
	const action = "hardware.cpu.pinning.update"
	const templateRoot = "/boot/config/plugins/dockerMan/templates-user"
	label := "io.unraid-cli.cpu-inherit=" + disk.ID()
	name := "cli-inherit-" + disk.ID()
	volume := name + "-data"
	const image = "cli-test-image:local"
	scan := func() []string {
		return strings.Fields(s.docker(t, "ps", "-aq", "--no-trunc", "--filter", "label="+label))
	}
	targetBefore := observeInheritedCPUs(t, s, s.target)
	siblingBefore := observeInheritedCPUs(t, s, s.sibling)
	if targetBefore.ID != s.target || targetBefore.Name != "/"+targetName || siblingBefore.ID != s.sibling || siblingBefore.Name != "/"+siblingName {
		t.Fatal("unexpected original fixtures")
	}
	checkSiblings := func() {
		t.Helper()
		if observeInheritedCPUs(t, s, s.target) != targetBefore || observeInheritedCPUs(t, s, s.sibling) != siblingBefore {
			t.Fatal("CPU inheritance operation changed another container")
		}
	}
	scope := "template:" + name
	if len(scan()) != 0 || slices.Contains(strings.Fields(s.docker(t, "volume", "ls", "-q")), volume) {
		t.Fatal("CPU inheritance fixture already exists")
	}
	s.docker(t, "volume", "create", "--label", label, volume)
	t.Cleanup(func() { s.docker(t, "volume", "rm", volume) })
	t.Cleanup(func() {
		for _, id := range scan() {
			if !containerID.MatchString(id) || id == s.target || id == s.sibling {
				t.Fatal("unexpected cleanup scope")
			}
			s.docker(t, "rm", "-f", id)
		}
	})
	cpu := strings.FieldsFunc(targetBefore.Effective, func(r rune) bool { return r == ',' || r == '-' })[0]
	// Use an existing image directory for the marker volume. Creating a mount
	// point in the writable layer would make the fixture ineligible for replacement.
	oldID := s.docker(t, "run", "-d", "--pull=never", "--network=none", "--name", name, "--label", label, "--label", "net.unraid.docker.managed=dockerman", "--cpuset-cpus", cpu, "--mount", "type=volume,source="+volume+",target=/usr/bin,volume-nocopy", image, "/fixture")
	before := observeInheritedCPUs(t, s, oldID)
	if before.ID != oldID || before.Mask != cpu || before.Local != cpu || before.Effective != cpu || before.Parent == cpu || !strings.Contains(before.Mounts, volume) {
		t.Fatal("expected a running single-CPU fixture with a broader parent mask and its own volume")
	}
	volumeIdentity := s.docker(t, "volume", "inspect", "--format", "{{.Name}} {{.CreatedAt}} {{.Mountpoint}}", volume)
	marker := []byte(disk.ID())
	markerPath := func(pid int) string { return fmt.Sprintf("/proc/%d/root/usr/bin/inheritance-marker", pid) }
	mustLive(t, os.WriteFile(markerPath(before.PID), marker, 0600))
	checkMarker := func(pid int) {
		t.Helper()
		got, err := os.ReadFile(markerPath(pid))
		mustLive(t, err)
		if !bytes.Equal(got, marker) || s.docker(t, "volume", "inspect", "--format", "{{.Name}} {{.CreatedAt}} {{.Mountpoint}}", volume) != volumeIdentity {
			t.Fatal("fixture volume or marker changed")
		}
	}
	createXML := func(name, mask string) (string, string) {
		t.Helper()
		path := filepath.Join(templateRoot, "my-"+name+".xml")
		body := fmt.Sprintf("<Container version=\"2\"><Name>%s</Name><Repository>%s</Repository><Network>none</Network><CPUset>%s</CPUset><Overview>inheritance-marker</Overview></Container>\n", name, image, mask)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		mustLive(t, err)
		t.Cleanup(func() { mustLive(t, os.Remove(path)) })
		_, err = f.WriteString(body)
		closeErr := f.Close()
		mustLive(t, err)
		mustLive(t, closeErr)
		return path, body
	}
	path, initial := createXML(name, cpu)
	otherPath, otherXML := createXML(siblingName, siblingBefore.Mask)
	readXML := func(file string) string { t.Helper(); b, err := os.ReadFile(file); mustLive(t, err); return string(b) }
	verifyBefore := func(expected string) {
		t.Helper()
		if observeInheritedCPUs(t, s, oldID) != before || readXML(path) != expected || readXML(otherPath) != otherXML || !slices.Equal(scan(), []string{oldID}) {
			t.Fatal("rejected operation changed the pinned fixture or a template")
		}
		checkMarker(before.PID)
		checkSiblings()
	}

	agent := func(args ...string) []byte {
		t.Helper()
		b, _ := liveCommand(t, trusted, 0, liveAgent, append([]string{"--state-dir", stateDir}, args...)...)
		return b
	}
	type policy struct {
		Mode    string
		Domains map[string]string
	}
	var original policy
	mustLive(t, json.Unmarshal(agent("policy", "get"), &original))
	if original.Mode != "read_write" || original.Domains["docker"] != "read_write" || original.Domains["hardware"] != "read_only" {
		t.Fatal("unexpected guest policy")
	}
	t.Cleanup(func() {
		var p policy
		mustLive(t, json.Unmarshal(agent("policy", "set", "--domain", "hardware=read_only"), &p))
		if p.Mode != original.Mode || !maps.Equal(p.Domains, original.Domains) {
			t.Fatal("failed to restore domain policy")
		}
	})
	agent("policy", "set", "--domain", "hardware=read_write")
	issue := func(actions, targets []string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "cpu.token")
		v := agent("token", "issue", "--out", path, "--label", "cpu-inherit", "--actions", strings.Join(actions, ","), "--targets", strings.Join(targets, ","))
		if !recordID.MatchString(strings.TrimSpace(string(v))) {
			t.Fatal("failed to issue fixture token")
		}
		return path
	}
	actions := []string{action, "docker.container.update"}
	targets := []string{oldID, scope}
	token := issue(actions, targets)
	input := map[string]any{"target": oldID, "cpus": "", "recreate": true, "template": name}
	cli := func(token, verb string, in map[string]any, success bool, extra ...string) ([]byte, string) {
		t.Helper()
		payload, err := json.Marshal(in)
		mustLive(t, err)
		args := []string{"--server", base, "--token-file", token, "--json", verb, action, "--input", string(payload)}
		if verb == "call" {
			args = append(args, "--apply")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, liveCLI, append(args, extra...)...)
		cmd.Env = trusted
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err = cmd.Run()
		var exit *exec.ExitError
		if success && err != nil || !success && (!errors.As(err, &exit) || exit.ExitCode() != 2 && exit.ExitCode() != 3) || ctx.Err() != nil {
			t.Fatalf("unexpected CLI result for %s: %v", verb, err)
		}
		return stdout.Bytes(), stderr.String()
	}
	_, implicit := cli(token, "plan", map[string]any{"target": oldID, "cpus": ""}, false)
	if !strings.Contains(implicit, "HTTP 409") {
		t.Fatal("implicit replacement did not return a preflight conflict")
	}
	verifyBefore(initial)

	planBody, err := json.Marshal(map[string]any{"action": "update", "input": input})
	mustLive(t, err)
	for _, tc := range []struct{ label, token string }{
		{"container grant only", issue(actions, []string{oldID})},
		{"hardware action only", issue([]string{action}, targets)},
	} {
		_, msg := cli(tc.token, "plan", input, false)
		if !strings.Contains(msg, "input does not match action schema") {
			t.Fatalf("%s CLI accepted recreation fields in its visible schema", tc.label)
		}
		secret, err := os.ReadFile(tc.token)
		mustLive(t, err)
		r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/api/v2/workflows/hardware.cpu.pinning/plans", bytes.NewReader(planBody))
		mustLive(t, err)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(secret)))
		resp, err := client.Do(r)
		if err != nil {
			t.Fatalf("%s direct HTTPS plan failed", tc.label)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s direct plan returned HTTP %d", tc.label, resp.StatusCode)
		}
		verifyBefore(initial)
	}
	b, _ := cli(token, "plan", input, true)
	var p struct{ ID string }
	mustLive(t, json.Unmarshal(b, &p))
	if p.ID == "" {
		t.Fatal("missing plan ID")
	}
	drift := strings.Replace(initial, "inheritance-marker", "changed-marker", 1)
	mustLive(t, os.WriteFile(path, []byte(drift), 0600))
	_, msg := cli(token, "call", input, false, "--plan", p.ID)
	if !strings.Contains(msg, "HTTP 409") {
		t.Fatal("stale template plan was not rejected")
	}
	verifyBefore(drift)
	mustLive(t, os.WriteFile(path, []byte(initial), 0600))

	req := disk.ID()
	data, _ := cli(token, "call", input, true, "--request-id", req)
	var run struct {
		ID, Status, Action string
		RequestID          string `json:"request_id"`
		Targets            []string
		Results            []struct {
			Target, Status string
			Evidence       struct {
				Old         string `json:"old_id"`
				New         string `json:"new_id"`
				Effective   string `json:"effective_cpus"`
				Mounts      string `json:"mounts_digest"`
				Siblings    string `json:"siblings_digest"`
				Template    string `json:"template_digest"`
				Live, Saved *string
				Inherited   bool
			}
		}
	}
	mustLive(t, json.Unmarshal(data, &run))
	if run.ID == "" || run.Status != "succeeded" || run.Action != action || run.RequestID != req || !slices.Equal(run.Targets, targets) || len(run.Results) != len(targets) {
		t.Fatalf("replacement receipt lacks the bound input targets or completion (status %q)", run.Status)
	}
	newID := ""
	currentTemplate := readXML(path)
	var managed struct {
		Name, Repository, Overview, Network string
		CPUs                                []string `xml:"CPUset"`
	}
	mustLive(t, xml.Unmarshal([]byte(currentTemplate), &managed))
	if managed.Name != name || managed.Repository != image || managed.Network != "none" || managed.Overview != "inheritance-marker" || len(managed.CPUs) > 1 || len(managed.CPUs) == 1 && managed.CPUs[0] != "" {
		t.Fatal("wrong DockerMan template after clearing CPU pinning")
	}
	for i, row := range run.Results {
		if row.Target != targets[i] || row.Status != "succeeded" {
			t.Fatal("missing successful scoped result")
		}
		ev := row.Evidence
		if !containerID.MatchString(ev.New) || ev.Old != oldID || ev.New == oldID || newID != "" && ev.New != newID || !ev.Inherited || ev.Live == nil || *ev.Live != "" || ev.Saved == nil || *ev.Saved != "" || ev.Effective != before.Parent || ev.Mounts == "" || ev.Siblings == "" || ev.Template != fmt.Sprintf("%x", sha256.Sum256([]byte(currentTemplate))) {
			t.Fatal("incomplete native replacement evidence")
		}
		newID = ev.New
	}
	if newID == "" || !slices.Equal(scan(), []string{newID}) || slices.Contains(strings.Fields(s.docker(t, "ps", "-aq", "--no-trunc")), oldID) {
		t.Fatal("old container remained or replacement is missing")
	}
	after := observeInheritedCPUs(t, s, newID)
	if after.Name != before.Name || after.Mask != "" || after.Local != "" || after.Effective != after.Parent || after.Parent != before.Parent || after.Mounts != before.Mounts {
		t.Fatal("replacement did not inherit the parent CPU mask or retain its mounts")
	}
	checkMarker(after.PID)
	checkSiblings()
	replay, _ := cli(token, "call", input, true, "--request-id", req)
	var first, second map[string]any
	mustLive(t, json.Unmarshal(data, &first))
	mustLive(t, json.Unmarshal(replay, &second))
	if !reflect.DeepEqual(first, second) || !slices.Equal(scan(), []string{newID}) || observeInheritedCPUs(t, s, newID) != after || readXML(path) != currentTemplate || readXML(otherPath) != otherXML {
		t.Fatal("replay changed the container, templates or receipt")
	}
	checkMarker(after.PID)
	checkSiblings()
}
