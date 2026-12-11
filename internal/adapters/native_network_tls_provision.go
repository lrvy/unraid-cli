package adapters

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const tlsProvision = "network.tls_certificate.provision"
const provisionPHP = "/usr/local/emhttp/plugins/dynamix/include/ProvisionCert.php"
const provisionBundle = "/boot/config/ssl/certs/certificate_bundle.pem"
const provisionSSL = "/usr/bin/openssl"

var myUnraidCert = regexp.MustCompile(`^\*\.([a-z0-9]+(-[a-z0-9]+)*\.)+myunraid\.net$`)

// var.ini can contain unrelated account identifiers. Return only the fields
// required for this action and a fingerprint of the key file's metadata.
// Neither this local projection nor the Go adapter opens the license file.
const provisionPublicState = `
$v = @parse_ini_file('/var/local/emhttp/var.ini', false, INI_SCANNER_RAW);
$p = $v['regFILE'] ?? '';
if (($v['regCheck'] ?? null) !== '' || empty($v['regTy']) ||
    !preg_match('~^/boot/config/[A-Za-z0-9_.-]+\.key$~D', $p) ||
    realpath($p) !== $p || !is_file($p) || !is_readable($p)) exit(1);
$s = stat($p);
if (!$s || $s['size'] < 1) exit(1);
echo json_encode(['license' => hash('sha256', implode(':', [$p, $s['dev'], $s['ino'], $s['size'], $s['mtime']])),
    'mode' => $v['USE_SSL'] ?? '', 'port' => $v['PORTSSL'] ?? '']);`

type provisionState struct {
	ip                       netip.Addr
	port                     int
	mode, boot, licenseStamp string
	leaf                     *x509.Certificate
	nginx                    map[string]string
}

func (s provisionState) generation() string {
	fingerprint := "absent"
	if s.leaf != nil {
		fingerprint = hash(string(s.leaf.Raw))
	}
	return hash(strings.Join([]string{s.boot, s.licenseStamp, s.ip.String(), strconv.Itoa(s.port), s.mode, fingerprint, s.nginx["NGINX_CERTNAME"], s.nginx["NGINX_LANFQDN"], s.nginx["NGINX_LANFQDN6"], s.nginx["NGINX_USESSL"]}, "\n"))
}
func (n NativeNetwork) provisionLeaf(ctx context.Context) (*x509.Certificate, error) {
	path := n.path(provisionBundle)
	dir := filepath.Dir(path)
	real, e := filepath.EvalSymlinks(dir)
	if e != nil || real != dir {
		return nil, errTarget
	}
	if _, e = os.Lstat(path + ".new"); !os.IsNotExist(e) {
		return nil, errTarget
	}
	st, e := os.Lstat(path)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > 256<<10 {
		return nil, errTarget
	}
	// The bundle also contains a private key. Ask OpenSSL for only the public
	// leaf. The agent never opens or backs up the bundle.
	out, e := n.run.run(ctx, provisionSSL, "x509", "-in", provisionBundle, "-outform", "PEM")
	if e != nil {
		return nil, errTarget
	}
	block, rest := pem.Decode([]byte(out))
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) > 0 {
		return nil, errTarget
	}
	leaf, e := x509.ParseCertificate(block.Bytes)
	if e != nil || !myUnraidCert.MatchString(strings.ToLower(leaf.Subject.CommonName)) {
		return nil, errTarget
	}
	return leaf, nil
}
func (n NativeNetwork) provisionState(ctx context.Context) (provisionState, error) {
	var s provisionState
	// Connect writes this noncredential runtime status to emhttp tmpfs. It is
	// also what the official ServerState component consumes for cloud connectivity.
	raw, e := regular(n.path("/var/local/emhttp/connectStatus.json"))
	if e != nil {
		return s, errTarget
	}
	var status struct {
		Connection string `json:"connectionStatus"`
	}
	if json.Unmarshal(raw, &status) != nil || status.Connection != "CONNECTED" {
		return s, errTarget
	}
	public, e := n.run.run(ctx, "/usr/bin/php", "-d", "display_errors=0", "-d", "log_errors=0", "-r", provisionPublicState)
	var state struct{ License, Mode, Port string }
	if e != nil || json.Unmarshal([]byte(public), &state) != nil || !managementID.MatchString(state.License) {
		return s, errTarget
	}
	s.licenseStamp = state.License
	s.boot, e = file(n.path("/proc/sys/kernel/random/boot_id"))
	if e != nil || s.boot == "" {
		return s, errTarget
	}
	s.mode = state.Mode
	if s.mode != "yes" && s.mode != "no" && s.mode != "auto" {
		return s, errTarget
	}
	raw, e = regular(n.path("/var/local/emhttp/nginx.ini"))
	if e != nil {
		return s, errTarget
	}
	s.nginx = parseINI(string(raw))[""]
	s.port, e = strconv.Atoi(state.Port)
	if e != nil || s.port < 1 || s.port > 65535 || s.nginx["NGINX_PORTSSL"] != strconv.Itoa(s.port) {
		return s, errTarget
	}
	addr := s.nginx["NGINX_LANIP"]
	if addr == "" {
		addr = s.nginx["NGINX_LANIP6"]
	}
	s.ip, e = netip.ParseAddr(addr)
	if e != nil || s.ip.IsMulticast() || s.ip.IsUnspecified() {
		return s, errTarget
	}
	// Dial only an address assigned to this machine, with an explicit SNI and
	// without DNS, so a stale nginx.ini cannot send probes to a different NAS.
	local, e := net.InterfaceAddrs()
	if e != nil {
		return s, errTarget
	}
	found := false
	for _, a := range local {
		prefix, e := netip.ParsePrefix(a.String())
		if e == nil && prefix.Addr().Unmap() == s.ip.Unmap() {
			found = true
		}
	}
	if !found {
		return s, errTarget
	}
	s.leaf, e = n.provisionLeaf(ctx)
	return s, e
}
func (s provisionState) eligible() bool {
	return s.leaf == nil || !s.leaf.NotAfter.After(time.Now().Add(30*24*time.Hour))
}
func (n NativeNetwork) ProvisionCertificateVersion(ctx context.Context) (string, error) {
	s, e := n.provisionState(ctx)
	if e != nil || !s.eligible() {
		return "", errTarget
	}
	return s.generation(), nil
}
func (s provisionState) hostname() string {
	label := strings.NewReplacer(".", "-", ":", "-").Replace(s.ip.String())
	return strings.Replace(strings.ToLower(s.leaf.Subject.CommonName), "*", label, 1)
}
func (n NativeNetwork) ProvisionCertificate(ctx context.Context) (Reference, error) {
	if e := authorize(ctx, tlsProvision, "host"); e != nil {
		return Reference{}, e
	}
	fd, e := syscall.Open(n.path("/run/unraid-cli-provision-cert.lock"), syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	defer syscall.Close(fd)
	if syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return Reference{}, ErrNotApplied
	}
	before, e := n.provisionState(ctx)
	if e != nil || !before.eligible() {
		return Reference{}, ErrNotApplied
	}
	// The official CLI mode alone owns license handling and upstream issuance.
	// Never expose its stderr/stdout or infer that a failed request was harmless.
	_, e = n.run.run(ctx, "/usr/bin/php", "-d", "short_open_tag=1", "-d", "display_errors=0", "-d", "log_errors=0", provisionPHP)
	if e != nil {
		return Reference{}, errors.New("official certificate request outcome unknown")
	}
	leaf, e := n.provisionLeaf(ctx)
	if e != nil || leaf == nil || before.leaf != nil && (bytes.Equal(leaf.Raw, before.leaf.Raw) || !leaf.NotAfter.After(before.leaf.NotAfter) || !strings.EqualFold(leaf.Subject.CommonName, before.leaf.Subject.CommonName)) {
		return Reference{}, errors.New("new official certificate not verified")
	}
	now := time.Now()
	if leaf.NotBefore.After(now) || !leaf.NotAfter.After(now) {
		return Reference{}, errors.New("new certificate validity not verified")
	}
	expected := before
	expected.leaf = leaf
	host := expected.hostname()
	if leaf.VerifyHostname(host) != nil {
		return Reference{}, errors.New("new certificate hostname not verified")
	}
	// Authenticate the public chain against the local system trust store.
	if _, e = n.run.run(ctx, provisionSSL, "verify", "-purpose", "sslserver", "-verify_hostname", host, "-untrusted", provisionBundle, provisionBundle); e != nil {
		return Reference{}, errors.New("new certificate trust chain not verified")
	}
	// Issuance can take time. Recheck the local license, management endpoint
	// and nginx generation before reloading this certificate.
	pending, e := n.provisionState(ctx)
	if e != nil || pending.leaf == nil || !bytes.Equal(leaf.Raw, pending.leaf.Raw) || pending.boot != before.boot || pending.licenseStamp != before.licenseStamp || pending.mode != before.mode || pending.ip != before.ip || pending.port != before.port || !maps.Equal(pending.nginx, before.nginx) {
		return Reference{}, errors.New("issued certificate awaiting local configuration review")
	}
	if _, e = n.run.run(ctx, nginxService, "reload"); e != nil {
		return Reference{}, errors.New("issued certificate awaiting local service verification")
	}
	after, e := n.provisionState(ctx)
	if e != nil || after.leaf == nil || !bytes.Equal(leaf.Raw, after.leaf.Raw) || after.mode != before.mode || after.ip != before.ip || after.port != before.port || after.boot != before.boot || after.licenseStamp != before.licenseStamp || after.nginx["NGINX_USESSL"] != after.mode || after.nginx["NGINX_CERTPATH"] != provisionBundle {
		return Reference{}, errors.New("issued certificate configuration not verified")
	}
	fqdnKey := "NGINX_LANFQDN"
	if after.ip.Is6() {
		fqdnKey += "6"
	}
	defaultURL, parseErr := url.Parse(after.nginx["NGINX_DEFAULTURL"])
	redirect := parseErr == nil && strings.EqualFold(defaultURL.Hostname(), host) && defaultURL.Scheme == "https" && (defaultURL.Port() == strconv.Itoa(after.port) || defaultURL.Port() == "" && after.port == 443)
	if !strings.EqualFold(after.nginx[fqdnKey], host) || parseErr != nil || defaultURL.Hostname() == "" || redirect != (after.mode == "auto") {
		return Reference{}, errors.New("issued certificate virtual host not verified")
	}
	endpoint := managementCert{hostname: host, endpoint: net.JoinHostPort(after.ip.String(), strconv.Itoa(after.port))}
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for endpoint.probe(wait, leaf) != nil {
		select {
		case <-wait.Done():
			return Reference{}, errors.New("issued certificate not observed on local nginx")
		case <-time.After(100 * time.Millisecond):
		}
	}
	op := "initial"
	if before.leaf != nil {
		op = "renew"
	}
	return Reference{Ref: "sha256:" + hash(string(leaf.Raw)), Values: map[string]string{"operation": op, "expires": leaf.NotAfter.UTC().Format(time.RFC3339), "ssl_mode": after.mode, "served": "true", "default_redirect": strconv.FormatBool(redirect)}}, nil
}
