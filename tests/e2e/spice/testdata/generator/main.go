//go:build consolematrix

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"math/big"
	"net"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/server"
)

const vm = "30daf65c-eb77-4ba0-86bd-ed7155808819"
const action = "vm.console.open"

func must[T any](v T, e error) T {
	if e != nil {
		panic(e)
	}
	return v
}
func check(e error) {
	if e != nil {
		panic(e)
	}
}

func run() {
	port := flag.Int("spice-port", 5903, "SPICE port in the libvirt graphics fixture")
	flag.Parse()
	if *port < 1 || *port > 65535 || flag.NArg() == 0 {
		panic("supply one or more HTTP(S) loopback origins and a valid -spice-port")
	}
	binDir := filepath.Dir(must(os.Executable()))
	state := must(os.MkdirTemp(filepath.Join(binDir, "tmp"), "state-"))
	defer os.RemoveAll(state)
	secret := disk.ID()
	tokenFile := filepath.Join(state, "operator")
	check(os.WriteFile(tokenFile, []byte(secret), 0600))
	cfg := config.Default()
	cfg.Mode = config.RW
	cfg.Tokens = []config.Token{{ID: "console-matrix", Hash: disk.Hash([]byte(secret)), Created: time.Now(), Actions: []string{action}, Targets: []string{"vm:" + vm}}}
	check(config.Save(state, cfg))
	// Simulated capability discovery, with the production native VM adapter installed.
	a, _ := adapters.NewFake()
	xml := fmt.Sprintf("<domain type='kvm' id='7'><name>SPICE Fixture</name><uuid>%s</uuid><memory unit='KiB'>65536</memory><vcpu>1</vcpu><devices><graphics type='spice' port='%d'/></devices></domain>", vm, *port)
	a.VMs = adapters.ConsoleMatrixVM(vm, xml)
	handler := must(server.NewWithAdapters(state, "fixture", a))
	defer handler.Close()
	ts := httptest.NewUnstartedServer(handler)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	check(err)
	cert := x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "disposable console fixture"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der := must(x509.CreateCertificate(rand.Reader, &cert, &cert, pub, priv))
	caFile := filepath.Join(state, "ca.pem")
	check(os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}}, MinVersion: tls.VersionTLS12}
	ts.StartTLS()
	defer ts.Close()
	var rows []map[string]string
	for _, arg := range flag.Args() {
		origin := must(url.Parse(arg))
		ip, err := netip.ParseAddr(origin.Hostname())
		if err != nil || !ip.IsLoopback() || !catalog.ValidWebUIHost(origin.Host) || origin.User != nil || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" || (origin.Path != "" && origin.Path != "/") || (origin.Scheme != "http" && origin.Scheme != "https") {
			panic("expected an HTTP(S) loopback IP origin, got " + arg)
		}
		origin.Path = ""
		in := must(json.Marshal(map[string]string{"target": vm, "webui_host": origin.Host}))
		cmd := exec.Command(filepath.Join(binDir, "fixture-unraid-cli"), "--server", ts.URL, "--token-file", tokenFile, "--json", "call", action, "--input", string(in), "--apply")
		cmd.Env = []string{"CONSOLE_MATRIX_CA=" + caFile, "GODEBUG=x509usefallbackroots=1", "HOME=" + state}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		output, err := cmd.Output()
		if err != nil {
			panic(fmt.Errorf("CLI: %w: %s", err, stderr.String()))
		}
		var r struct {
			ID, Status, Action string
			Targets            []string
			Request            string `json:"request_id"`
			Results            []struct {
				Status, Target string
				Evidence       struct {
					Ref    string
					Values map[string]string
				}
			}
		}
		check(json.Unmarshal(output, &r))
		if r.Status != "succeeded" || r.Action != action || len(r.Results) != 1 || !slices.Equal(r.Targets, []string{"vm:" + vm}) || len(r.ID) != 64 || r.Request == "" || strings.TrimSpace(stderr.String()) != r.Request {
			panic("invalid gateway receipt")
		}
		row := r.Results[0]
		v := row.Evidence.Values
		if row.Status != "succeeded" || row.Target != "vm:"+vm || row.Evidence.Ref != vm || v["protocol"] != "spice" || v["authentication"] != "webui_session" {
			panic("invalid console evidence")
		}
		path := must(url.ParseRequestURI(v["webui_path"]))
		if path.IsAbs() || path.Host != "" || path.Path != "/plugins/dynamix.vm.manager/spice.html" || path.Query().Get("host") != origin.Host || path.Query().Get("port") != fmt.Sprintf("/wsproxy/%d/", *port) {
			panic("unexpected relative SPICE URI")
		}
		rows = append(rows, map[string]string{"origin": origin.String(), "authority": origin.Host, "webui_path": v["webui_path"], "url": origin.ResolveReference(path).String(), "run_id": r.ID, "protocol": v["protocol"], "authentication": v["authentication"]})
	}
	check(json.NewEncoder(os.Stdout).Encode(rows))
}
func main() {
	defer func() {
		if v := recover(); v != nil {
			fmt.Fprintln(os.Stderr, v)
			os.Exit(1)
		}
	}()
	run()
}
