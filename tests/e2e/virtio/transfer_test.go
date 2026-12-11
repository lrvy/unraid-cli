//go:build linux && amd64 && integration

package virtio_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const (
	archiveHost = "fedorapeople.org"
	archivePath = "/groups/virt/virtio-win/direct-downloads/archive-virtio/virtio-win-0.1.285-1/virtio-win-0.1.285.iso"
	mediaDir    = "/mnt/user/isos"
	mediaName   = "virtio-win-0.1.285-1.iso"
	siblingName = "virtio-win-0.1.284-1.iso"
	mediaSHA    = "e14cf2b94492c3e925f0070ba7fdfedeb2048c91eea9c5a5afb30232a3976331"
	mediaBytes  = int64(789645312)
)

func requireTransferGuest(t *testing.T) int64 {
	t.Helper()
	if os.Getenv("UNRAID_CLI_VIRTIO_E2E") != "1" {
		t.Skip("requires the disposable VirtIO archive guest")
	}
	read := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if !slices.Contains(strings.Fields(string(read("/proc/cmdline"))), "unraid_cli_virtio_acceptance=1") ||
		strings.TrimSpace(string(read("/sys/class/block/vda/ro"))) != "1" {
		t.Fatal("missing dedicated guest boot marker or read-only source disk")
	}
	var src struct {
		Name, SHA256 string
		UpstreamURL  string `json:"upstream_url"`
		Size         int64
	}
	if err := json.Unmarshal(read("/fixture/source.json"), &src); err != nil {
		t.Fatal(err)
	}
	if src.Name != mediaName || src.UpstreamURL != "https://"+archiveHost+archivePath || src.SHA256 != mediaSHA || src.Size != mediaBytes {
		t.Fatalf("unexpected Fedora archive metadata: %+v", src)
	}
	ips, err := net.DefaultResolver.LookupHost(t.Context(), archiveHost)
	if err != nil || !slices.Equal(ips, []string{"127.0.0.1"}) {
		t.Fatalf("archive must resolve only to the guest listener: %v, %v", ips, err)
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(mediaDir, &fs); err != nil || fs.Type != 0x9123683e {
		t.Fatalf("expected a private Btrfs output mount at %s: type %x, %v", mediaDir, fs.Type, err)
	}
	if entries, err := os.ReadDir(mediaDir); err != nil || len(entries) != 0 {
		t.Fatalf("guest media directory must be empty: %v, %v", entries, err)
	}
	return src.Size
}

type credentials struct {
	roots         *x509.CertPool
	ca, cert, key string
}

func newCredentials(t *testing.T, dir string) credentials {
	t.Helper()
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "VirtIO guest CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(2 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: archiveHost},
		NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, DNSNames: []string{archiveHost}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafPub, leafKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, leafPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, typ string, der []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	c := credentials{ca: write("ca.pem", "CERTIFICATE", caDER), cert: write("server.pem", "CERTIFICATE", leafDER), key: write("server.key", "PRIVATE KEY", keyDER), roots: x509.NewCertPool()}
	root, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	c.roots.AddCert(root)
	return c
}

type origin struct {
	attempts atomic.Int64
	done     chan error
}

func startOrigin(t *testing.T, certs credentials, size int64, sourcePath string) *origin {
	t.Helper()
	disk, err := os.Open(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { disk.Close() })
	l, err := net.Listen("tcp4", "127.0.0.1:443")
	if err != nil {
		t.Fatal(err)
	}
	o := &origin{done: make(chan error, 1)}
	server := &http.Server{TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}, ReadHeaderTimeout: 5 * time.Second}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o.attempts.Add(1) != 1 || r.Method != http.MethodGet || r.Host != archiveHost || r.RequestURI != archivePath ||
			r.TLS == nil || r.TLS.ServerName != archiveHost || r.Header.Get("Range") != "" {
			http.Error(w, "unexpected archive request", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		n, err := io.Copy(w, io.NewSectionReader(disk, 0, size))
		if err == nil && n != size {
			err = fmt.Errorf("streamed %d of %d source bytes", n, size)
		}
		o.done <- err
	})
	stopped := make(chan error, 1)
	go func() { stopped <- server.ServeTLS(l, certs.cert, certs.key) }()
	t.Cleanup(func() {
		server.Close()
		if err := <-stopped; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("archive server: %v", err)
		}
	})
	return o
}

// Keep credentials in files. A command failure only reports the executable and stderr.
func command(t *testing.T, env []string, want int, binary string, args ...string) ([]byte, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var failure *exec.ExitError
	code := 0
	if err != nil {
		if ctx.Err() != nil || !errors.As(err, &failure) {
			t.Fatalf("%s: %v", filepath.Base(binary), err)
		}
		code = failure.ExitCode()
	}
	if code != want {
		t.Fatalf("%s exited %d, expected %d: %s", filepath.Base(binary), code, want, stderr.String())
	}
	return stdout.Bytes(), strings.TrimSpace(stderr.String())
}

type cliClient struct {
	env                    []string
	address, token, binary string
}

func (c cliClient) request(t *testing.T, want int, args ...string) ([]byte, string) {
	t.Helper()
	opts := []string{"--json", "--server", c.address, "--token-file", c.token}
	return command(t, c.env, want, c.binary, append(opts, args...)...)
}

func startAgent(t *testing.T, env []string, state, token string, certs credentials, binDir string) (cliClient, func()) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(binDir, "unraid-agent"), "--adapters", "native", "--state-dir", state, "--listen", addr, "--tls-cert", certs.cert, "--tls-key", certs.key)
	cmd.Env, cmd.Stderr = env, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		if err := cmd.Process.Kill(); err != nil {
			t.Errorf("stop guest agent: %v", err)
		}
		_ = cmd.Wait()
	})
	t.Cleanup(stop)
	c := cliClient{env: env, address: "https://" + addr, token: token, binary: filepath.Join(binDir, "unraid-cli")}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: certs.roots, MinVersion: tls.VersionTLS12}}
	defer tr.CloseIdleConnections()
	probe := http.Client{Transport: tr, Timeout: 2 * time.Second}
	for deadline := time.Now().Add(20 * time.Second); ; {
		resp, err := probe.Get(c.address + "/api/v2/info")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("agent readiness returned HTTP %d", resp.StatusCode)
			}
			return c, stop
		}
		if time.Now().After(deadline) {
			t.Fatalf("TLS agent readiness: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func checkPublishedISO(t *testing.T, f *os.File) {
	t.Helper()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() != mediaBytes {
		t.Fatalf("published ISO file metadata: %v, %v", st, err)
	}
	h := sha256.New()
	if n, err := io.Copy(h, f); err != nil || n != mediaBytes || hex.EncodeToString(h.Sum(nil)) != mediaSHA {
		t.Fatalf("published ISO readback: %d bytes, SHA-256 %x, %v", n, h.Sum(nil), err)
	}
	// ISO 9660 records each volume size and logical block size in both byte orders.
	const sectorSize = 2048
	var pvd [sectorSize]byte
	if _, err := f.ReadAt(pvd[:], 16*sectorSize); err != nil {
		t.Fatal(err)
	}
	sectors := uint32(mediaBytes / sectorSize)
	if !bytes.Equal(pvd[:7], []byte("\x01CD001\x01")) || strings.TrimSpace(string(pvd[40:72])) != "virtio-win-0.1.285" ||
		binary.LittleEndian.Uint32(pvd[80:84]) != sectors || binary.BigEndian.Uint32(pvd[84:88]) != sectors ||
		binary.LittleEndian.Uint16(pvd[128:130]) != sectorSize || binary.BigEndian.Uint16(pvd[130:132]) != sectorSize {
		t.Fatal("published Fedora image has an unexpected ISO 9660 primary volume descriptor")
	}
}

type transferReceipt struct {
	ID, Action, Status, Owner, Created string
	RequestID                          string `json:"request_id"`
	InputHash                          string `json:"input_hash"`
	Targets                            []string
	Results                            []struct {
		Target, Status string
		Evidence       struct {
			Ref    string
			Values map[string]string
		}
	}
}

func decodeReceipt(t *testing.T, raw []byte) transferReceipt {
	t.Helper()
	var r transferReceipt
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestFedoraVirtIOTransferTLS(t *testing.T) {
	size := requireTransferGuest(t)
	runFedoraTransfer(t, size, "/dev/vda", "/tests")
}

func runFedoraTransfer(t *testing.T, size int64, source, binDir string) {
	t.Helper()
	agentBinary := filepath.Join(binDir, "unraid-agent")
	dir := t.TempDir()
	certs := newCredentials(t, dir)
	archive := startOrigin(t, certs, size, source)
	env := []string{"HOME=" + dir, "PATH=/usr/local/sbin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "SSL_CERT_FILE=" + certs.ca}
	state, token := filepath.Join(dir, "state"), filepath.Join(dir, "media.token")
	const action = "vm.virtio.download"
	const target = "vm-media:" + mediaName
	command(t, env, 0, agentBinary, "--state-dir", state, "policy", "set", "--only-write-domain", "vm")
	command(t, env, 0, agentBinary, "--state-dir", state, "token", "issue", "--label", "single-fedora-iso", "--actions", action+",vm.virtio.info", "--targets", target, "--out", token)
	c, stop := startAgent(t, env, state, token, certs, binDir)
	const transferID = "447853c9-e192-45dd-b52e-1022e2988ee1"
	const requestID = "d6b8e3ea-5e58-438a-a1f0-60dda07b96bd"
	jsonInput := func(v map[string]string) string {
		t.Helper()
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	input := func(name string) string {
		return jsonInput(map[string]string{"target": name, "sha256": mediaSHA, "transfer_id": transferID})
	}
	getInfo := func() map[string]string {
		t.Helper()
		body, _ := c.request(t, 0, "call", "vm.virtio.info", "--input", jsonInput(map[string]string{"target": mediaName}))
		var info struct{ Values map[string]string }
		if err := json.Unmarshal(body, &info); err != nil {
			t.Fatal(err)
		}
		return info.Values
	}
	if info := getInfo(); info["status"] != "absent" || info["iso"] != mediaName {
		t.Fatalf("unexpected initial media status: %v", info)
	}
	_, denied := c.request(t, 2, "plan", action, "--input", input(siblingName))
	if denied != "agent returned HTTP 403" {
		t.Fatalf("sibling plan did not return HTTP 403: %q", denied)
	}
	body, _ := c.request(t, 0, "plan", action, "--input", input(mediaName))
	var plan struct {
		ID, Action, Backend string
		Targets             []string
	}
	if err := json.Unmarshal(body, &plan); err != nil || plan.ID == "" || plan.Action != action || plan.Backend != "local" || !slices.Equal(plan.Targets, []string{target}) {
		t.Fatalf("incorrect native plan: %+v, %v", plan, err)
	}
	const deniedID = "d9b041ff-806d-432a-9fb1-653bae7b08ba"
	_, denied = c.request(t, 2, "call", action, "--input", input(siblingName), "--apply", "--plan", plan.ID, "--request-id", deniedID)
	if denied != deniedID+"\nagent returned HTTP 403" || archive.attempts.Load() != 0 {
		t.Fatalf("sibling apply must be denied before contacting the archive: %q, requests %d", denied, archive.attempts.Load())
	}
	args := []string{"call", action, "--input", input(mediaName), "--apply", "--request-id", requestID}
	body, printed := c.request(t, 0, append(slices.Clone(args), "--plan", plan.ID)...)
	run := decodeReceipt(t, body)
	idBytes, err := hex.DecodeString(run.ID)
	if err != nil || len(idBytes) != sha256.Size || printed != requestID || run.RequestID != requestID || run.Action != action ||
		run.Status != "succeeded" || !slices.Equal(run.Targets, []string{target}) || len(run.Results) != 1 {
		t.Fatalf("unexpected download receipt: %+v, printed request ID %q", run, printed)
	}
	row := run.Results[0]
	v := row.Evidence.Values
	if row.Target != target || row.Status != "succeeded" || row.Evidence.Ref != mediaName || v["status"] != "downloaded" || v["transfer_id"] != transferID || v["sha256"] != mediaSHA {
		t.Fatalf("download lacked verified publication evidence: %+v", row)
	}
	select {
	case err := <-archive.done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("download receipt preceded completion of the archive response")
	}
	path := filepath.Join(mediaDir, mediaName)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	checkPublishedISO(t, f)
	before, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if info := getInfo(); info["iso"] != mediaName || info["status"] != "available" || info["selected"] != "no" || info["sha256"] != mediaSHA {
		t.Fatalf("unexpected published media info: %v", info)
	}

	stop()
	c, _ = startAgent(t, env, state, token, certs, binDir)
	for _, key := range []string{run.ID, requestID} {
		raw, _ := c.request(t, 0, "run", "lookup", key)
		if r := decodeReceipt(t, raw); !reflect.DeepEqual(run, r) {
			t.Fatalf("lookup %s changed the original receipt: %+v", key, r)
		}
	}
	retry, printed := c.request(t, 0, args...)
	if printed != requestID || !reflect.DeepEqual(decodeReceipt(t, retry), run) || archive.attempts.Load() != 1 {
		t.Fatalf("retry did not preserve a single verified download: archive requests %d", archive.attempts.Load())
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) || after.Size() != mediaBytes {
		t.Fatalf("retry replaced or modified the original publication: %v", err)
	}
	if files, err := os.ReadDir(mediaDir); err != nil || len(files) != 1 || files[0].Name() != mediaName {
		t.Fatalf("unexpected files after publication: %v, %v", files, err)
	}
	t.Logf("one archive GET published %s, %d bytes, ISO 9660 volume virtio-win-0.1.285, SHA-256 %s, durable run %s", mediaName, mediaBytes, mediaSHA, run.ID)
}
