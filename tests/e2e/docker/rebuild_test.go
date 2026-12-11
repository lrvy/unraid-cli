//go:build linux && amd64 && integration

package docker_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/plans"
)

// Reproduce DockerMan's "rebuild ready" flag with an actual removed namespace
// provider. The private Engine and DockerMan tree are supplied by the suite.
func testRebuildAll(t *testing.T, s managementSession, trusted []string) {
	const action = "docker.containers.rebuild_all"
	const image = "cli-test-image:local"
	socket := requireAcceptanceGuest(t)
	sibling := func() string {
		return s.docker(t, "inspect", "--format", "{{.Id}} {{.State.Pid}} {{.State.StartedAt}}", s.sibling)
	}
	originalSibling := sibling()
	for _, present := range []bool{true, false} {
		branch := "provider_missing"
		if present {
			branch = "provider_replaced"
		}
		t.Run(branch, func(t *testing.T) {
			mark := disk.ID()
			peer, name := "provider-"+mark, "dependent-"+mark
			volume := "rebuild-" + mark
			// The unique volume belongs only to this case. Independently observe
			// its on-disk marker through both the old and replacement mount.
			s.docker(t, "volume", "create", "--label", acceptanceLabel+"="+mark, volume)
			mount := s.docker(t, "volume", "inspect", "--format", "{{.Mountpoint}}", volume)
			if !filepath.IsAbs(mount) {
				t.Fatal("fixture volume has no mountpoint")
			}
			probe := filepath.Join(mount, "probe")
			mustLive(t, os.WriteFile(probe, []byte(mark), 0600))
			startPeer := func() string {
				id := s.docker(t, "run", "-d", "--pull=never", "--network=none", "--name", peer, "--label", acceptanceLabel+"="+mark, image, "/fixture")
				if !containerID.MatchString(id) {
					t.Fatal("invalid provider ID")
				}
				return id
			}
			oldPeer := startPeer()
			old := s.docker(t, "run", "-d", "--pull=never", "--network=container:"+oldPeer, "--name", name, "--label", "net.unraid.docker.managed=dockerman", "--label", acceptanceLabel+"="+mark, "--mount", "type=volume,src="+volume+",dst=/stored", image, "/fixture")
			if !containerID.MatchString(old) || old == oldPeer {
				t.Fatal("invalid original ID")
			}
			path := filepath.Join("/boot/config/plugins/dockerMan/templates-user", "my-"+name+".xml")
			xml := "<Container version=\"2\"><Name>" + name + "</Name><Repository>" + image + "</Repository><Network>container:" + peer + "</Network></Container>"
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			mustLive(t, err)
			_, err = f.WriteString(xml)
			mustLive(t, err)
			mustLive(t, f.Close())
			t.Cleanup(func() {
				if !os.SameFile(socket, requireAcceptanceGuest(t)) {
					t.Fatal("fixture socket changed")
				}
				ids := strings.Fields(s.docker(t, "ps", "-aq", "--no-trunc", "--filter", "label="+acceptanceLabel+"="+mark))
				for _, id := range ids {
					if !containerID.MatchString(id) || id == s.sibling || id == s.target {
						t.Fatal("unexpected fixture cleanup identity")
					}
					s.docker(t, "rm", "-f", id)
				}
				s.docker(t, "volume", "rm", volume)
				if err := os.Remove(path); err != nil {
					t.Error(err)
				}
			})
			s.docker(t, "rm", "-f", oldPeer)
			if mode := s.docker(t, "inspect", "--format", "{{.HostConfig.NetworkMode}} {{.State.Status}}", old); mode != "container:"+oldPeer+" running" {
				t.Fatalf("Engine did not retain the stale namespace binding: %q", mode)
			}
			expectedMode, state := "none", "created"
			scope := []string{old}
			input := map[string]any{"targets": []string{old}}
			nextPeer := ""
			if present {
				nextPeer = startPeer()
				if nextPeer == oldPeer {
					t.Fatal("expected replacement provider ID")
				}
				expectedMode, state = "container:"+nextPeer, "running"
				denied := s.issue(t, []string{action}, scope)
				if b := denied(t, 2, "docker.containers", "rebuild_all", input, true); !bytes.Contains(b, []byte("403")) {
					t.Fatal("repair joined an unauthorized provider")
				}
				scope = append(scope, nextPeer)
			} else {
				// The global form also exposes immutable per-ID preflight versions.
				input = map[string]any{}
				scope = nil
			}
			_, token := s.issueWithToken(t, []string{action}, scope)
			cli := func(want int, args ...string) []byte {
				flags := append([]string{"--server", s.agentURL, "--token-file", token, "--json"}, args...)
				b, _ := liveCommand(t, trusted, want, liveCLI, flags...)
				return b
			}
			b, err := json.Marshal(input)
			mustLive(t, err)
			var plan plans.Plan
			mustLive(t, json.Unmarshal(cli(0, "plan", action, "--input", string(b)), &plan))
			if plan.ID == "" || plan.Versions[old] == "" {
				t.Fatal("missing approved full-ID version")
			}
			request := disk.ID()
			apply := func() []byte {
				return cli(0, "call", action, "--input", string(b), "--apply", "--plan", plan.ID, "--request-id", request)
			}
			out := apply()
			next := deploymentReceipt(t, out, action, old)
			if !containerID.MatchString(next) || next == old {
				t.Fatal("invalid replacement ID")
			}
			ids := strings.Fields(s.docker(t, "ps", "-aq", "--no-trunc"))
			if slices.Contains(ids, old) || !slices.Contains(ids, next) {
				t.Fatal("incorrect old/new Engine identities")
			}
			expected := next + " /" + name + " " + expectedMode + " " + state + " " + volume + " " + mount
			observation := s.docker(t, "inspect", "--format", `{{.Id}} {{.Name}} {{.HostConfig.NetworkMode}} {{.State.Status}} {{(index .Mounts 0).Name}} {{(index .Mounts 0).Source}}`, next)
			if observation != expected {
				t.Fatalf("replacement state, network or volume mismatch: %q", observation)
			}
			if nextPeer != "" {
				netNS := func(id string) string {
					pid := s.docker(t, "inspect", "--format", "{{.State.Pid}}", id)
					if n, e := strconv.Atoi(pid); e != nil || n < 2 {
						t.Fatal("expected running PID")
					}
					ns, e := os.Readlink(fmt.Sprintf("/proc/%s/ns/net", pid))
					mustLive(t, e)
					return ns
				}
				if netNS(next) != netNS(nextPeer) {
					t.Fatal("kernel network namespaces differ")
				}
			}
			probeData, err := os.ReadFile(probe)
			mustLive(t, err)
			if string(probeData) != mark || sibling() != originalSibling {
				t.Fatal("sibling or volume data changed")
			}
			if !bytes.Equal(bytes.TrimSpace(out), bytes.TrimSpace(apply())) || !bytes.Equal(bytes.TrimSpace(out), bytes.TrimSpace(cli(0, "run", "lookup", request))) {
				t.Fatal("saved receipt changed on lookup or replay")
			}
			all := s.issue(t, []string{action}, nil)
			var repeat liveReceipt
			mustLive(t, json.Unmarshal(all(t, 0, "docker.containers", "rebuild_all", nil, true), &repeat))
			if repeat.Status != "succeeded" || len(repeat.Results) != 0 {
				t.Fatal("healthy replacement was selected again")
			}
		})
	}
}
