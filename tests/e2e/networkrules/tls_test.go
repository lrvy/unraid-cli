//go:build linux && amd64 && integration

package networkrules_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const (
	agent    = "/tests/unraid-agent"
	cli      = "/tests/unraid-cli"
	persist  = "/boot/network-rules-e2e"
	operator = persist + "/operator.token"
	viewer   = persist + "/read-only.token"
)

func command(t *testing.T, env []string, want int, program string, args ...string) ([]byte, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var failure *exec.ExitError
	if ctx.Err() != nil || err != nil && !errors.As(err, &failure) {
		t.Fatalf("%s: %v", program, err)
	}
	if cmd.ProcessState.ExitCode() != want {
		t.Fatalf("%s %s exited %d, want %d: %s", program, args[0], cmd.ProcessState.ExitCode(), want, stderr.String())
	}
	return stdout.Bytes(), stderr.String()
}

type client struct {
	url  string
	env  []string
	http *http.Client
}

func (c client) request(t *testing.T, token string, want int, args ...string) ([]byte, string) {
	t.Helper()
	return command(t, c.env, want, cli, append([]string{"--server", c.url, "--token-file", token, "--json"}, args...)...)
}

func startAgent(t *testing.T, phase int) client {
	t.Helper()
	dir := t.TempDir()
	env := []string{"HOME=" + dir, "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	state := persist + "/agent"
	if phase == 1 {
		command(t, env, 0, agent, "--state-dir", state, "policy", "set", "--only-write-domain", "network")
		command(t, env, 0, agent, "--state-dir", state, "token", "issue", "--label", "network-rules", "--actions", getAction+","+updateAction, "--targets", "host", "--out", operator)
		command(t, env, 0, agent, "--state-dir", state, "token", "issue", "--label", "read-only-network-rules", "--actions", getAction, "--targets", "host", "--out", viewer)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "network rules guest"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, certPEM, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	proc := exec.Command(agent, "--adapters", "native", "--state-dir", state, "--listen", addr, "--tls-cert", certFile, "--tls-key", keyFile)
	proc.Env, proc.Stderr = env, os.Stderr
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proc.Process.Kill(); _ = proc.Wait() })
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("cannot trust guest agent certificate")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	t.Cleanup(tr.CloseIdleConnections)
	httpClient := http.Client{Transport: tr, Timeout: time.Second}
	c := client{"https://" + addr, append(env, "SSL_CERT_FILE="+certFile), &httpClient}
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		res, err := httpClient.Get(c.url + "/api/v2/info")
		if err != nil {
			continue
		}
		res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated probe returned %d", res.StatusCode)
		}
		return c
	}
	t.Fatal("loopback TLS listener did not become ready")
	return client{}
}
