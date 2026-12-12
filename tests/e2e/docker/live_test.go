//go:build linux && amd64 && integration

package docker_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	liveAgent       = "/tests/unraid-agent"
	liveCLI         = "/tests/unraid-cli"
	dockerSocket    = "/var/run/docker.sock"
	targetName      = "codex-cli-target"
	siblingName     = "codex-cli-sibling"
	fixtureVolume   = "cli-fixture-keep"
	acceptanceLabel = "com.unraid-cli.acceptance"
)

var (
	containerID = regexp.MustCompile(`^[0-9a-f]{64}$`)
	recordID    = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`)
)

// The integration build tag selects the suite. The boot marker selects the
// disposable guest whose local Docker Engine the suite may mutate.
func requireAcceptanceGuest(t *testing.T) os.FileInfo {
	t.Helper()
	cmdline, err := os.ReadFile("/proc/cmdline")
	mustLive(t, err)
	var found bool
	for _, arg := range strings.Fields(string(cmdline)) {
		key, value, _ := strings.Cut(arg, "=")
		if key != "unraid_cli_docker_acceptance" {
			continue
		}
		if found || value != "1" {
			t.Fatal("invalid or ambiguous Docker acceptance boot marker")
		}
		found = true
	}
	if !found {
		requirePrivateInstalledEngine(t)
	}
	socket, err := os.Lstat(dockerSocket)
	mustLive(t, err)
	if socket.Mode().Type() != os.ModeSocket {
		t.Fatal("local Docker path must be a Unix socket")
	}
	return socket
}

func mustLive(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func liveCertificates(t *testing.T, dir string) (ca, cert, key string, roots *x509.CertPool) {
	t.Helper()
	caPub, caPriv, e := ed25519.GenerateKey(rand.Reader)
	mustLive(t, e)
	srvPub, srvPriv, e := ed25519.GenerateKey(rand.Reader)
	mustLive(t, e)
	now := time.Now()
	issuer := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "temporary acceptance CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	server := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "agent"},
		NotBefore:    issuer.NotBefore,
		NotAfter:     issuer.NotAfter,
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		DNSNames:     []string{"localhost"},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	caDER, e := x509.CreateCertificate(rand.Reader, issuer, issuer, caPub, caPriv)
	mustLive(t, e)
	srvDER, e := x509.CreateCertificate(rand.Reader, server, issuer, srvPub, caPriv)
	mustLive(t, e)
	private, e := x509.MarshalPKCS8PrivateKey(srvPriv)
	mustLive(t, e)
	write := func(name, kind string, der []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		mustLive(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0600))
		return path
	}
	ca = write("ca.pem", "CERTIFICATE", caDER)
	cert = write("server.pem", "CERTIFICATE", srvDER)
	key = write("key.pem", "PRIVATE KEY", private)
	root, e := x509.ParseCertificate(caDER)
	mustLive(t, e)
	roots = x509.NewCertPool()
	roots.AddCert(root)
	return
}

func liveCommand(t *testing.T, env []string, expected int, binary string, args ...string) ([]byte, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	e := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("%s timed out", filepath.Base(binary))
	}
	code := 0
	if e != nil {
		var x *exec.ExitError
		if !errors.As(e, &x) {
			t.Fatal(e)
		}
		code = x.ExitCode()
	}
	if code != expected {
		t.Fatalf("%s exited with status %d, expected %d", filepath.Base(binary), code, expected)
	}
	return stdout.Bytes(), strings.TrimSpace(stderr.String())
}

type liveReceipt struct {
	ID                    string `json:"id"`
	RequestID             string `json:"request_id"`
	Owner, Action, Status string
	Targets               []string
	Results               []struct {
		Target, Status string
		Evidence       struct {
			ID, State, Version string
			Started            string `json:"started_at"`
			Absent             bool
		}
	}
}

type managementCall func(t *testing.T, wantExit int, workflow, verb string, input map[string]any, apply bool) []byte
type managementSession struct {
	target, sibling string
	agentURL        string
	agentClient     *http.Client
	docker          func(*testing.T, ...string) string
	issueWithToken  func(*testing.T, []string, []string) (managementCall, string)
}

func (s managementSession) issue(t *testing.T, actions, targets []string) managementCall {
	t.Helper()
	call, _ := s.issueWithToken(t, actions, targets)
	return call
}

func TestDockerLiveProcessTLS(t *testing.T) {
	socket := requireAcceptanceGuest(t)
	dir := t.TempDir()
	env := []string{"PATH=/tests:/bin:/usr/bin", "HOME=" + dir, "TMPDIR=/tmp", "LC_ALL=C", "DOCKER_HOST=unix://" + dockerSocket}
	docker := func(t *testing.T, args ...string) string {
		t.Helper()
		out, _ := liveCommand(t, env, 0, "/bin/docker", append([]string{"--host=unix://" + dockerSocket}, args...)...)
		return strings.TrimSpace(string(out))
	}
	inspect := func(t *testing.T, id, format string) string {
		t.Helper()
		return docker(t, "inspect", "--type", "container", "--format", format, id)
	}
	// Resolve only the two known names. Check the daemon's canonical name as
	// well as its label, then pin the full IDs in both the token and all writes.
	containerIdentity := func(t *testing.T, name string) string {
		t.Helper()
		template := `{"ID":{{json .Id}},"Name":{{json .Name}},"Label":{{json (index .Config.Labels "` + acceptanceLabel + `")}}}`
		var identity struct{ ID, Name, Label string }
		mustLive(t, json.Unmarshal([]byte(inspect(t, name, template)), &identity))
		if !containerID.MatchString(identity.ID) || identity.Name != "/"+name || identity.Label != "docker" {
			t.Fatalf("container %q is not a labeled acceptance fixture", name)
		}
		return identity.ID
	}
	target := containerIdentity(t, targetName)
	sibling := containerIdentity(t, siblingName)
	if target == sibling {
		t.Fatal("target and sibling resolve to the same Engine ID")
	}

	type volumeRecord struct{ Name, Label, Driver, Mountpoint, CreatedAt string }
	volumeIdentity := func(t *testing.T) volumeRecord {
		t.Helper()
		template := `{"Name":{{json .Name}},"Label":{{json (index .Labels "` + acceptanceLabel + `")}},"Driver":{{json .Driver}},"Mountpoint":{{json .Mountpoint}},"CreatedAt":{{json .CreatedAt}}}`
		data := docker(t, "volume", "inspect", "--format", template, fixtureVolume)
		var record volumeRecord
		mustLive(t, json.Unmarshal([]byte(data), &record))
		if record.Name != fixtureVolume || record.Label != "docker" || record.Driver == "" || record.CreatedAt == "" || !filepath.IsAbs(record.Mountpoint) {
			t.Fatal("named volume is not the labeled local acceptance fixture")
		}
		return record
	}
	originalVolume := volumeIdentity(t)
	verifyFixtures := func(t *testing.T, targetPresent bool) {
		t.Helper()
		current, err := os.Lstat(dockerSocket)
		mustLive(t, err)
		if current.Mode().Type() != os.ModeSocket || !os.SameFile(socket, current) {
			t.Fatal("Docker socket changed during acceptance")
		}
		if containerIdentity(t, siblingName) != sibling || (targetPresent && containerIdentity(t, targetName) != target) {
			t.Fatal("fixture name no longer refers to its original Engine ID")
		}
		if volumeIdentity(t) != originalVolume {
			t.Fatal("fixture volume changed during acceptance")
		}
	}
	state := func(t *testing.T, id string) string {
		t.Helper()
		return inspect(t, id, "{{.State.Status}}")
	}
	if state(t, target) != "running" || state(t, sibling) != "running" {
		t.Fatal("both fixtures must initially be running")
	}
	identity := func(t *testing.T, id string) string {
		t.Helper()
		return inspect(t, id, "{{.Id}} {{.State.Status}} {{.State.Pid}} {{.State.StartedAt}}")
	}

	ca, cert, key, roots := liveCertificates(t, dir)
	trusted := append(slices.Clone(env), "SSL_CERT_FILE="+ca)
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	t.Cleanup(transport.CloseIdleConnections)
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := &http.Client{Timeout: 25 * time.Second, Transport: transport, CheckRedirect: noRedirect}
	unixTransport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", dockerSocket)
	}}
	t.Cleanup(unixTransport.CloseIdleConnections)
	engine := &http.Client{Timeout: 25 * time.Second, Transport: unixTransport, CheckRedirect: noRedirect}
	agentCmd := func(args ...string) []byte {
		t.Helper()
		out, _ := liveCommand(t, env, 0, liveAgent, append([]string{"--state-dir", dir}, args...)...)
		return out
	}
	var policy struct {
		Mode    string
		Domains map[string]string
	}
	mustLive(t, json.Unmarshal(agentCmd("policy", "set", "--only-write-domain", "docker"), &policy))
	if policy.Mode != "read_write" || policy.Domains["docker"] != "read_write" {
		t.Fatal("docker policy not enabled")
	}
	for k, v := range policy.Domains {
		if k != "docker" && v != "read_only" {
			t.Fatalf("unexpected policy %q=%q", k, v)
		}
	}
	token := filepath.Join(dir, "operator.token")
	actions := strings.Join([]string{
		"docker.inspect.get", "docker.container.logs.get", "docker.container.stats.get",
		"docker.container.size.get", "docker.lifecycle.pause", "docker.lifecycle.unpause",
		"docker.lifecycle.stop", "docker.lifecycle.start", "docker.lifecycle.restart", "docker.container.remove",
	}, ",")
	owner := strings.TrimSpace(string(agentCmd("token", "issue", "--out", token, "--label", "live-engine-fixture", "--actions", actions, "--targets", target)))
	if !recordID.MatchString(owner) {
		t.Fatal("token issuance returned an invalid record ID")
	}
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	mustLive(t, e)
	addr := ln.Addr().String()
	mustLive(t, ln.Close())
	base := "https://" + addr
	proc := exec.Command(liveAgent, "--state-dir", dir, "--listen", addr, "--tls-cert", cert, "--tls-key", key)
	proc.Env = env
	mustLive(t, proc.Start())
	t.Cleanup(func() { _ = proc.Process.Kill(); _ = proc.Wait() })
	ready := false
	for end := time.Now().Add(25 * time.Second); time.Now().Before(end); {
		resp, e := client.Get(base + "/api/v2/info")
		if e == nil {
			resp.Body.Close()
			if resp.StatusCode != 401 {
				t.Fatalf("readiness HTTP %d", resp.StatusCode)
			}
			ready = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		t.Fatal("TLS agent did not become ready")
	}
	session := managementSession{
		target: target, sibling: sibling, docker: docker,
		agentURL: base, agentClient: client,
		issueWithToken: func(t *testing.T, actions, targets []string) (managementCall, string) {
			t.Helper()
			path := filepath.Join(t.TempDir(), "operator.token")
			args := []string{"--state-dir", dir, "token", "issue", "--label", "management-fixture", "--out", path, "--actions", strings.Join(actions, ",")}
			if len(targets) > 0 {
				args = append(args, "--targets", strings.Join(targets, ","))
			}
			out, _ := liveCommand(t, env, 0, liveAgent, args...)
			if !recordID.MatchString(strings.TrimSpace(string(out))) {
				t.Fatal("invalid token record")
			}
			return func(t *testing.T, code int, workflow, verb string, input map[string]any, apply bool) []byte {
				t.Helper()
				if input == nil {
					input = map[string]any{}
				}
				b, e := json.Marshal(input)
				mustLive(t, e)
				args := []string{"--server", base, "--token-file", path, "--json", "call", workflow, "--action", verb, "--input", string(b)}
				if apply {
					args = append(args, "--apply")
				}
				stdout, errText := liveCommand(t, trusted, code, liveCLI, args...)
				if code != 0 {
					return []byte(errText)
				}
				return stdout
			}, path
		},
	}
	t.Run("native_reports", func(t *testing.T) {
		runNativeReports(t, agentCmd, trusted, base)
	})
	t.Run("hardware_cpupin", func(t *testing.T) { testHardwareCPUPin(t, session, dir) })
	t.Run("hardware_cpu_inherit", func(t *testing.T) { testHardwareCPUInherit(t, session, dir, base, trusted, client) })
	t.Run("container_exec", func(t *testing.T) { testContainerExec(t, session, dir) })
	t.Run("images", func(t *testing.T) { testImages(t, session) })
	t.Run("networks", func(t *testing.T) {
		t.Run("dual_stack", func(t *testing.T) { testDualStackBridge(t, session, trusted) })
		testNetworks(t, session)
	})
	t.Run("dockerman", func(t *testing.T) { testDockerman(t, session) })
	t.Run("batch", func(t *testing.T) { testBatch(t, session) })
	t.Run("a2_domain_ceilings", func(t *testing.T) { testA2DomainCeilings(t, session, agentCmd) })
	t.Run("a3_rejected_plans", func(t *testing.T) { testA3RejectedPlans(t, session, trusted, cert, key) })
	t.Run("a4_partial_batch", func(t *testing.T) { testA4PartialBatch(t, session, trusted) })
	t.Run("rebuild_all", func(t *testing.T) { testRebuildAll(t, session, trusted) })
	t.Run("deployment", func(t *testing.T) { testDeployment(t, session) })
	t.Run("image_update_networks", func(t *testing.T) { testImageUpdateNetworks(t, session, trusted) })
	t.Run("volumes", func(t *testing.T) { testVolumeManagement(t, session) })
	verifyFixtures(t, true)
	originalSibling := identity(t, sibling)
	targetStarted := inspect(t, target, "{{.State.StartedAt}}")
	siblingOK := func(t *testing.T) {
		t.Helper()
		if got := identity(t, siblingName); got != originalSibling {
			t.Fatalf("sibling changed: %q -> %q", originalSibling, got)
		}
	}

	input := func(id string) string { return fmt.Sprintf(`{"target":%q}`, id) }
	cli := func(t *testing.T, code int, args ...string) ([]byte, string) {
		t.Helper()
		return liveCommand(t, trusted, code, liveCLI, append([]string{"--server", base, "--token-file", token, "--json"}, args...)...)
	}
	get := func(t *testing.T, workflow string, out any) {
		t.Helper()
		data, _ := cli(t, 0, "call", workflow, "--action", "get", "--input", input(target))
		mustLive(t, json.Unmarshal(data, out))
	}
	write := func(t *testing.T, workflow, action string) (liveReceipt, []byte) {
		t.Helper()
		verifyFixtures(t, true)
		b, req := cli(t, 0, "call", workflow, "--action", action, "--input", input(target), "--apply")
		var r liveReceipt
		mustLive(t, json.Unmarshal(b, &r))
		if !recordID.MatchString(req) || r.RequestID != req || r.ID == "" || r.Owner != owner {
			t.Fatalf("%s receipt is not bound to the request and token", action)
		}
		if r.Action != workflow+"."+action || r.Status != "succeeded" || !slices.Equal(r.Targets, []string{target}) || len(r.Results) != 1 {
			t.Fatalf("%s receipt did not complete for the authorized target", action)
		}
		row := r.Results[0]
		if row.Target != target || row.Evidence.ID != target || row.Status != "succeeded" {
			t.Fatalf("%s lacks native completion evidence for the target", action)
		}
		return r, b
	}
	t.Run("inspect", func(t *testing.T) {
		var v struct {
			ID, State, Version string
			Started            string `json:"started_at"`
		}
		get(t, "docker.inspect", &v)
		if v.ID != target || v.State != state(t, target) || v.Started != targetStarted || v.Version == "" {
			t.Fatal("container inspection disagrees with Engine ID, state or start timestamp")
		}
	})
	t.Run("logs", func(t *testing.T) {
		var v struct {
			ID, Stdout, Stderr string
			Truncated          *bool
		}
		get(t, "docker.container.logs", &v)
		if v.ID != target || v.Truncated == nil || *v.Truncated {
			t.Fatal("expected complete logs for the target")
		}
		hasLine := func(text, line string) bool { return slices.Contains(strings.Split(text, "\n"), line) }
		if !hasLine(v.Stdout, "fixture-ready") || !hasLine(v.Stderr, "fixture-stderr") {
			t.Fatal("missing expected stdout or stderr fixture marker")
		}
		if strings.Contains(v.Stdout, "fixture-stderr") || strings.Contains(v.Stderr, "fixture-ready") {
			t.Fatal("stdout and stderr were mixed")
		}
	})
	t.Run("stats", func(t *testing.T) {
		type sample struct {
			ID   string
			Read time.Time
			CPU  struct {
				Usage struct {
					Total *uint64 `json:"total_usage"`
				} `json:"cpu_usage"`
			} `json:"cpu_stats"`
			Memory   struct{ Limit *uint64 } `json:"memory_stats"`
			Networks map[string]struct {
				Rx uint64 `json:"rx_bytes"`
				Tx uint64 `json:"tx_bytes"`
			}
		}
		sampleEngine := func() sample {
			t.Helper()
			resp, e := engine.Get("http://engine/containers/" + target + "/stats?stream=false&one-shot=true")
			mustLive(t, e)
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("original Engine stats status %d", resp.StatusCode)
			}
			var s sample
			mustLive(t, json.NewDecoder(resp.Body).Decode(&s))
			if s.ID != target || s.Read.IsZero() || s.CPU.Usage.Total == nil {
				t.Fatalf("Engine stats incomplete: id=%q read=%v cpu=%v", s.ID, s.Read, s.CPU.Usage.Total)
			}
			return s
		}
		var v struct {
			ID    string
			Read  time.Time `json:"read_at"`
			CPU   *uint64   `json:"cpu_usage_ns"`
			Limit *uint64   `json:"memory_limit_bytes"`
			Rx    *uint64   `json:"network_rx_bytes"`
			Tx    *uint64   `json:"network_tx_bytes"`
		}
		before := sampleEngine()
		get(t, "docker.container.stats", &v)
		after := sampleEngine()
		totals := func(s sample) (rx, tx uint64) {
			for _, n := range s.Networks {
				rx += n.Rx
				tx += n.Tx
			}
			return
		}
		minRx, minTx := totals(before)
		maxRx, maxTx := totals(after)
		if v.ID != target || v.Read.Before(before.Read) || v.Read.After(after.Read) {
			t.Fatal("CLI stats did not come from this target and sampling interval")
		}
		within := func(value *uint64, lo, hi uint64) bool { return value != nil && lo <= *value && *value <= hi }
		if !within(v.CPU, *before.CPU.Usage.Total, *after.CPU.Usage.Total) || !reflect.DeepEqual(v.Limit, after.Memory.Limit) {
			t.Fatal("CLI CPU or memory counters disagree with the Engine samples")
		}
		if !within(v.Rx, minRx, maxRx) || !within(v.Tx, minTx, maxTx) {
			t.Fatal("CLI network counters are outside the Engine sample interval")
		}
	})
	t.Run("size", func(t *testing.T) {
		var v struct {
			ID       string
			Writable *int64 `json:"writable_bytes"`
			Root     *int64 `json:"root_fs_bytes"`
		}
		get(t, "docker.container.size", &v)
		expected := docker(t, "inspect", "--type", "container", "--size", "--format", "{{.SizeRw}} {{.SizeRootFs}}", target)
		if v.ID != target || v.Writable == nil || v.Root == nil || *v.Writable < 0 || *v.Root <= 0 || fmt.Sprintf("%d %d", *v.Writable, *v.Root) != expected {
			t.Fatalf("size mismatch: %+v / %s", v, expected)
		}
	})
	t.Run("target_scope", func(t *testing.T) {
		verifyFixtures(t, true)
		_, msg := cli(t, 2, "call", "docker.lifecycle", "--action", "stop", "--input", input(sibling), "--apply")
		if !strings.Contains(msg, "HTTP 403") {
			t.Fatal("expected explicit HTTP 403 scope denial")
		}
		siblingOK(t)
	})
	var stopped liveReceipt
	var stopBody []byte
	for _, step := range []struct{ op, before, after string }{{"pause", "running", "paused"}, {"unpause", "paused", "running"}, {"stop", "running", "exited"}} {
		t.Run(step.op, func(t *testing.T) {
			if before := state(t, target); before != step.before {
				t.Skipf("requires %s; Engine currently reports %s", step.before, before)
			}
			r, b := write(t, "docker.lifecycle", step.op)
			e := r.Results[0].Evidence
			if e.State != step.after || e.Version == "" || e.Started != targetStarted || state(t, target) != step.after {
				t.Fatalf("Engine state or start timestamp disagrees with %s receipt", step.op)
			}
			siblingOK(t)
			if step.op == "stop" {
				stopped, stopBody = r, b
			}
		})
	}
	sameReceipt := func(t *testing.T, got []byte) {
		t.Helper()
		var a, b any
		mustLive(t, json.Unmarshal(got, &a))
		mustLive(t, json.Unmarshal(stopBody, &b))
		if !reflect.DeepEqual(a, b) {
			t.Fatal("durable stop receipt changed")
		}
	}
	removed := false
	replay := func(t *testing.T) {
		t.Helper()
		verifyFixtures(t, !removed)
		if removed {
			// Only replay the old ID while its former name is still absent.
			resp, err := engine.Get("http://engine/containers/" + targetName + "/json")
			mustLive(t, err)
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Fatal("fixture name was reused after removal")
			}
		}
		r, e := http.NewRequest("POST", base+"/api/v2/workflows/docker.lifecycle/actions/stop", strings.NewReader(`{"input":`+input(target)+`}`))
		mustLive(t, e)
		secret, e := os.ReadFile(token)
		mustLive(t, e)
		r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(secret)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Idempotency-Key", stopped.RequestID)
		resp, e := client.Do(r)
		mustLive(t, e)
		defer resp.Body.Close()
		b, e := io.ReadAll(resp.Body)
		mustLive(t, e)
		if resp.StatusCode != 200 {
			t.Fatalf("stop replay HTTP %d", resp.StatusCode)
		}
		sameReceipt(t, b)
	}
	t.Run("repeat_lookup", func(t *testing.T) {
		if stopped.ID == "" {
			t.Skip("no successful stop receipt")
		}
		for _, id := range []string{stopped.ID, stopped.RequestID} {
			b, _ := cli(t, 0, "run", "lookup", id)
			sameReceipt(t, b)
		}
		replay(t)
		if state(t, target) != "exited" {
			t.Fatal("replay changed stopped target")
		}
		siblingOK(t)
	})
	for _, step := range []struct{ op, before string }{{"start", "exited"}, {"restart", "running"}} {
		t.Run(step.op, func(t *testing.T) {
			if before := state(t, target); before != step.before {
				t.Skipf("requires %s; Engine currently reports %s", step.before, before)
			}
			previous := inspect(t, target, "{{.State.StartedAt}}")
			r, _ := write(t, "docker.lifecycle", step.op)
			evidence := r.Results[0].Evidence
			actual := inspect(t, targetName, "{{.Id}} {{.State.Status}} {{.State.StartedAt}}")
			newTime, err := time.Parse(time.RFC3339Nano, evidence.Started)
			mustLive(t, err)
			oldTime, err := time.Parse(time.RFC3339Nano, previous)
			mustLive(t, err)
			if evidence.State != "running" || evidence.Version == "" || !newTime.After(oldTime) || actual != target+" running "+evidence.Started {
				t.Fatalf("Engine observation %q disagrees with %s receipt, previous start %s", actual, step.op, previous)
			}
			siblingOK(t)
		})
	}
	t.Run("old_stop_receipt_while_running", func(t *testing.T) {
		if stopped.ID == "" || state(t, target) != "running" {
			t.Skip("requires original stop receipt and a running target")
		}
		before := identity(t, target)
		for _, id := range []string{stopped.ID, stopped.RequestID} {
			got, _ := cli(t, 0, "run", "lookup", id)
			sameReceipt(t, got)
		}
		replay(t)
		if got := identity(t, targetName); got != before {
			t.Fatalf("replaying completed stop changed live container: %q -> %q", before, got)
		}
		siblingOK(t)
	})
	finalStop := false
	t.Run("stop_before_remove", func(t *testing.T) {
		if state(t, target) != "running" {
			t.Skip("second stop requires a running container")
		}
		currentStart := inspect(t, target, "{{.State.StartedAt}}")
		r, _ := write(t, "docker.lifecycle", "stop")
		evidence := r.Results[0].Evidence
		if r.RequestID == stopped.RequestID || evidence.State != "exited" || evidence.Started != currentStart || evidence.Version == "" || state(t, target) != "exited" {
			t.Fatal("last stop did not produce a fresh verified receipt")
		}
		finalStop = true
		siblingOK(t)
	})
	t.Run("remove", func(t *testing.T) {
		if !finalStop || state(t, target) != "exited" {
			t.Skip("requires verified second stop before removal")
		}
		if got := inspect(t, targetName, "{{.Id}}"); got != target {
			t.Fatal("fixture name no longer refers to original target")
		}
		type mount struct{ Type, Name, Source, Destination string }
		var mounts []mount
		mustLive(t, json.Unmarshal([]byte(inspect(t, target, "{{json .Mounts}}")), &mounts))
		if !slices.ContainsFunc(mounts, func(m mount) bool {
			return m.Type == "volume" && m.Name == fixtureVolume && m.Source == originalVolume.Mountpoint && filepath.IsAbs(m.Destination)
		}) {
			t.Fatalf("disposable container never mounted %s", fixtureVolume)
		}
		r, _ := write(t, "docker.container", "remove")
		if !r.Results[0].Evidence.Absent {
			t.Fatal("remove receipt lacks absence evidence")
		}
		resp, e := engine.Get("http://engine/containers/" + target + "/json")
		mustLive(t, e)
		defer resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("direct Engine inspect after remove returned %d", resp.StatusCode)
		}
		siblingOK(t)
		removed = true
	})
	t.Run("named_volume_after_remove", func(t *testing.T) {
		if !removed {
			t.Skip("requires confirmed removal of container that mounted the volume")
		}
		if actual := volumeIdentity(t); actual != originalVolume {
			t.Fatal("volume identity changed on container removal")
		}
	})
	t.Run("repeat_after_remove", func(t *testing.T) {
		if !removed || stopped.ID == "" {
			t.Skip("requires original stop receipt and confirmed removal")
		}
		replay(t)
	})
	t.Run("sibling_still_running", func(t *testing.T) { siblingOK(t) })
}
