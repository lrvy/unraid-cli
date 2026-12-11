//go:build linux && amd64 && integration

package docker_test

import (
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/runs"
)

// Run only against the installed distribution's disposable private daemon.
// The proxy replaces the Docker socket in each test Agent's mount namespace.
// The parent retains the original daemon socket for independent observations.
func TestDockerAcceptedWriteLostResponse(t *testing.T) {
	requirePrivateInstalledEngine(t)
	initialSocket := requireAcceptanceGuest(t)
	// /var/run is an absolute symlink to /run in the test appliance.
	// Resolve it before crossing /proc/PID/root, or the absolute link would
	// restart path resolution in the observer's mount namespace.
	enginePath, err := filepath.EvalSymlinks(dockerSocket)
	mustLive(t, err)
	parentNS, err := os.Stat("/proc/self/ns/mnt")
	mustLive(t, err)
	for _, scenario := range []struct {
		name     string
		readback bool
	}{{"inspect_available", true}, {"inspect_unavailable", false}} {
		t.Run(scenario.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "a4-loss-")
			mustLive(t, err)
			t.Cleanup(func() {
				if err := os.RemoveAll(dir); err != nil {
					t.Error(err)
				}
			})
			ca, cert, key, roots := liveCertificates(t, dir)
			env := []string{"PATH=/tests:/bin:/sbin:/usr/bin:/usr/sbin:/usr/local/sbin", "HOME=" + dir, "LC_ALL=C", "TMPDIR=/tmp", "SSL_CERT_FILE=" + ca}
			docker := func(args ...string) string {
				t.Helper()
				b, _ := liveCommand(t, env, 0, "/usr/bin/docker", append([]string{"--host=unix://" + dockerSocket}, args...)...)
				return strings.TrimSpace(string(b))
			}
			label := "a4-response-" + disk.ID()
			id := docker("run", "--detach", "--pull=never", "--network=none", "--label", acceptanceLabel+"="+label, "cli-test-image:local", "/fixture")
			if !containerID.MatchString(id) {
				t.Fatal("Docker did not return a full ID for the new fixture")
			}
			t.Cleanup(func() {
				if !os.SameFile(initialSocket, requireAcceptanceGuest(t)) || docker("inspect", "--format", `{{index .Config.Labels "com.unraid-cli.acceptance"}}`, id) != label {
					t.Fatal("A4 fixture identity changed before cleanup")
				}
				docker("rm", "--force", id)
			})
			since := time.Now()
			proxyPath := filepath.Join(dir, "proxy.sock")
			p := startLostResponseProxy(t, dockerSocket, proxyPath, id)
			socketInfo, err := os.Stat(proxyPath)
			mustLive(t, err)
			stateDir := filepath.Join(dir, "agent")
			admin := func(args ...string) string {
				t.Helper()
				b, _ := liveCommand(t, env, 0, liveAgent, append([]string{"--state-dir", stateDir}, args...)...)
				return strings.TrimSpace(string(b))
			}
			admin("policy", "set", "--only-write-domain", "docker")
			issue := func(name string) (record, token, path string) {
				t.Helper()
				path = filepath.Join(dir, name+".token")
				record = admin("token", "issue", "--out", path, "--actions", lostStop, "--targets", id)
				data, err := os.ReadFile(path)
				mustLive(t, err)
				if !recordID.MatchString(record) || len(strings.TrimSpace(string(data))) == 0 {
					t.Fatal("invalid ephemeral token issuance")
				}
				return record, strings.TrimSpace(string(data)), path
			}
			ownerID, owner, tokenFile := issue("owner")
			peerID, peer, _ := issue("peer")
			if ownerID == peerID || owner == peer {
				t.Fatal("expected two distinct scoped principals")
			}
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			mustLive(t, err)
			address := ln.Addr().String()
			mustLive(t, ln.Close())
			transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
			t.Cleanup(transport.CloseIdleConnections)
			g := lossGateway{base: "https://" + address, owner: owner, peer: peer, ownerID: ownerID, client: &http.Client{
				Timeout: 35 * time.Second, Transport: transport,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			}}
			var cmd *exec.Cmd
			stopAgent := func() {
				if cmd != nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
					cmd = nil
					transport.CloseIdleConnections()
				}
			}
			t.Cleanup(stopAgent)
			restart := func() lossGateway {
				t.Helper()
				stopAgent()
				// Only this new process and its children see the proxy at dockerd's
				// public socket. The shell contents and the socket destination are fixed.
				unshare, err := exec.LookPath("unshare")
				mustLive(t, err)
				process := exec.Command(unshare, "--mount", "--propagation", "private", "--", "/bin/sh", "-ceu",
					`mount --bind "$1" /var/run/docker.sock
test -S /var/run/docker.sock && test "$1" -ef /var/run/docker.sock || exit 1
shift
exec "$@"`, "a4-loss", proxyPath,
					liveAgent, "--state-dir", stateDir, "--adapters", "native", "--listen", address, "--tls-cert", cert, "--tls-key", key)
				process.Env = env
				mustLive(t, process.Start())
				cmd = process
				for deadline := time.Now().Add(25 * time.Second); time.Now().Before(deadline); {
					res, err := g.client.Get(g.base + "/api/v2/info")
					if err != nil {
						time.Sleep(100 * time.Millisecond)
						continue
					}
					res.Body.Close()
					if res.StatusCode != 401 {
						t.Fatalf("anonymous probe returned HTTP %d", res.StatusCode)
					}
					child := "/proc/" + strconv.Itoa(cmd.Process.Pid)
					childNS, err := os.Stat(child + "/ns/mnt")
					mustLive(t, err)
					if os.SameFile(parentNS, childNS) {
						t.Fatal("Agent shares the observer's mount namespace")
					}
					bound, err := os.Stat(child + "/root" + enginePath)
					mustLive(t, err)
					actual, err := os.Stat(dockerSocket)
					mustLive(t, err)
					if !os.SameFile(initialSocket, actual) {
						t.Fatal("observer's Docker socket was replaced")
					}
					if !os.SameFile(socketInfo, bound) || os.SameFile(actual, bound) {
						t.Fatalf("Agent's %s does not identify the isolated proxy socket", enginePath)
					}
					return g
				}
				t.Fatal("private Agent did not become ready with the fault-proxy socket")
				return lossGateway{}
			}
			direct := adapters.NewDocker(dockerSocket)
			rec := exerciseLostStop(t, id, scenario.readback, p, restart, func() adapters.Container {
				t.Helper()
				c, err := direct.Inspect(t.Context(), id)
				mustLive(t, err)
				return c
			}, func() { docker("start", id) }, func() {
				t.Helper()
				events := strings.Fields(docker("events", "--since", since.UTC().Format(time.RFC3339Nano),
					"--until", time.Now().UTC().Format(time.RFC3339Nano), "--filter", "type=container", "--filter", "event=stop",
					"--filter", "container="+id, "--format", "{{.Actor.ID}}"))
				if !slices.Equal(events, []string{id}) {
					t.Fatalf("Engine recorded %d stop events for the test target", len(events))
				}
			})
			body, _ := liveCommand(t, env, 0, liveCLI, "--server", g.base, "--token-file", tokenFile, "--json", "run", "lookup", rec.RequestID)
			var fromCLI runs.Run
			mustLive(t, json.Unmarshal(body, &fromCLI))
			if !reflect.DeepEqual(rec, fromCLI) {
				t.Fatal("CLI receipt differs from the persisted HTTPS result")
			}
		})
	}
}
