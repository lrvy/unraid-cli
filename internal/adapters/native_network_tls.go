package adapters

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const tlsAction = "network.tls_certificate.update"
const nginxService = "/etc/rc.d/rc.nginx"

type managementCert struct {
	hostname, endpoint, path string
	old                      []byte
	leaf                     *x509.Certificate
}

func checkedPair(bundle []byte) (*x509.Certificate, error) {
	rest := bytes.TrimSpace(bundle)
	keys := 0
	for len(rest) > 0 {
		if !bytes.HasPrefix(rest, []byte("-----BEGIN ")) {
			return nil, errTarget
		}
		block, remaining := pem.Decode(rest)
		if block == nil || len(block.Headers) > 0 {
			return nil, errTarget
		}
		switch block.Type {
		case "CERTIFICATE":
		case "PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY":
			keys++
		default:
			return nil, errTarget
		}
		rest = bytes.TrimSpace(remaining)
	}
	if keys != 1 {
		return nil, errTarget
	}
	pair, e := tls.X509KeyPair(bundle, bundle)
	if e != nil || len(pair.Certificate) == 0 {
		return nil, errTarget
	}
	return x509.ParseCertificate(pair.Certificate[0])
}
func (n NativeNetwork) managementCert() (managementCert, error) {
	var out managementCert
	v, e := file(n.path("/var/local/emhttp/var.ini"))
	if e != nil {
		return out, e
	}
	settings := parseINI(v)[""]
	name := settings["NAME"]
	if !configHostname.MatchString(name) || settings["USE_SSL"] != "yes" {
		return out, errTarget
	}
	actualName, e := file(n.path("/proc/sys/kernel/hostname"))
	if e != nil || name != actualName {
		return out, errTarget
	}
	labels := []string{name}
	if domain := settings["LOCAL_TLD"]; domain != "" {
		labels = append(labels, strings.Split(domain, ".")...)
	}
	for _, label := range labels {
		if !configHostname.MatchString(label) {
			return out, errTarget
		}
	}
	out.hostname = strings.Join(labels, ".")
	if len(out.hostname) > 253 {
		return out, errTarget
	}
	port, e := strconv.Atoi(settings["PORTSSL"])
	if e != nil || port < 1 || port > 65535 {
		return out, errTarget
	}
	ini, e := file(n.path("/var/local/emhttp/nginx.ini"))
	if e != nil {
		return out, e
	}
	nginx := parseINI(ini)[""]
	addr := nginx["NGINX_LANIP"]
	if addr == "" {
		addr = nginx["NGINX_LANIP6"]
	}
	ip, e := netip.ParseAddr(addr)
	if e != nil || ip.IsUnspecified() || ip.IsMulticast() {
		return out, errTarget
	}
	local, e := net.InterfaceAddrs()
	if e != nil {
		return out, e
	}
	found := false
	for _, entry := range local {
		prefix, e := netip.ParsePrefix(entry.String())
		if e == nil && prefix.Addr().Unmap() == ip.Unmap() {
			found = true
			break
		}
	}
	if !found {
		return out, errTarget
	}
	out.endpoint = net.JoinHostPort(addr, strconv.Itoa(port))
	out.path = n.path(filepath.Join("/boot/config/ssl/certs", name+"_unraid_bundle.pem"))
	out.old, e = regular(out.path)
	if e != nil {
		return out, e
	}
	out.leaf, e = checkedPair(out.old)
	return out, e
}

// The local endpoint can legitimately serve a self-signed certificate. The
// pin checks the precise leaf read from the operator-provided bundle.
func (m managementCert) probe(ctx context.Context, leaf *x509.Certificate) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	dial := tls.Dialer{Config: &tls.Config{
		MinVersion: tls.VersionTLS12, ServerName: m.hostname, InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 || !bytes.Equal(state.PeerCertificates[0].Raw, leaf.Raw) {
				return errors.New("different certificate served")
			}
			return nil
		},
	}}
	conn, e := dial.DialContext(ctx, "tcp", m.endpoint)
	if e != nil {
		return e
	}
	return conn.Close()
}
func (n NativeNetwork) CertificateVersion(ctx context.Context) (string, error) {
	m, e := n.managementCert()
	if e != nil {
		return "", e
	}
	if _, e = os.Lstat(m.path + ".previous"); !errors.Is(e, os.ErrNotExist) {
		return "", errTarget
	}
	if e = m.probe(ctx, m.leaf); e != nil {
		return "", e
	}
	return hash(m.hostname + "\n" + m.endpoint + "\n" + disk.Hash(m.old)), nil
}
func (n NativeNetwork) UpdateCertificate(ctx context.Context, secret string) (Reference, error) {
	if e := authorize(ctx, tlsAction, "host"); e != nil {
		return Reference{}, e
	}
	m, e := n.managementCert()
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	bundle := []byte(secret)
	if len(bundle) > 256<<10 {
		return Reference{}, ErrNotApplied
	}
	leaf, e := checkedPair(bundle)
	now := time.Now()
	if e != nil || leaf.VerifyHostname(m.hostname) != nil || now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return Reference{}, ErrNotApplied
	}
	if len(leaf.ExtKeyUsage) > 0 {
		ok := false
		for _, usage := range leaf.ExtKeyUsage {
			if usage == x509.ExtKeyUsageAny || usage == x509.ExtKeyUsageServerAuth {
				ok = true
			}
		}
		if !ok {
			return Reference{}, ErrNotApplied
		}
	}
	if e = m.probe(ctx, m.leaf); e != nil {
		return Reference{}, ErrNotApplied
	}
	// Keep a boot-device recovery copy across process interruption. Refuse to
	// overwrite an existing recovery copy, including a previous unknown run.
	backup := m.path + ".previous"
	f, e := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	_, writeErr := f.Write(m.old)
	syncErr := f.Sync()
	closeErr := f.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		return Reference{}, ErrNotApplied
	}
	saved, e := regular(m.path)
	if e != nil || !bytes.Equal(saved, m.old) {
		return Reference{}, ErrNotApplied
	}
	if e = disk.Write(m.path, bundle); e != nil {
		return Reference{}, e
	}
	if _, e = n.run.run(ctx, nginxService, "reload"); e == nil {
		actual, readErr := regular(m.path)
		if readErr == nil && bytes.Equal(actual, bundle) && m.probe(ctx, leaf) == nil {
			if e = os.Remove(backup); e != nil {
				return Reference{}, e
			}
			return Reference{Ref: "sha256:" + disk.Hash(leaf.Raw) + ":expires=" + leaf.NotAfter.UTC().Format(time.RFC3339)}, nil
		}
	}
	// A canceled client does not cancel the local restoration. Do not replace
	// an independently changed bundle; leave its recovery copy for the console.
	recoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 35*time.Second)
	defer cancel()
	current, err := regular(m.path)
	if err == nil && bytes.Equal(current, bundle) && disk.Write(m.path, m.old) == nil {
		if _, err = n.run.run(recoverCtx, nginxService, "reload"); err == nil && m.probe(recoverCtx, m.leaf) == nil {
			if err = os.Remove(backup); err == nil {
				return Reference{}, ErrNotApplied
			}
		}
	}
	return Reference{}, errors.New("certificate outcome unknown; recovery bundle retained")
}
