package adapters

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func syntheticManagementCert(t *testing.T, hostname string) []byte {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: hostname}, DNSNames: []string{hostname}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, e := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	priv, e := x509.MarshalECPrivateKey(key)
	if e != nil {
		t.Fatal(e)
	}
	return append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: priv})...)
}

func TestNativeNetworkCertificate(t *testing.T) {
	old := syntheticManagementCert(t, "fixture.test")
	next := syntheticManagementCert(t, "fixture.test")
	var active atomic.Pointer[tls.Certificate]
	reload := func(bundle []byte) {
		pair, e := tls.X509KeyPair(bundle, bundle)
		if e != nil {
			t.Fatal(e)
		}
		active.Store(&pair)
	}
	reload(old)
	mock := httptest.NewUnstartedServer(http.NotFoundHandler())
	mock.Config.ErrorLog = log.New(io.Discard, "", 0)
	mock.TLS = &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return active.Load(), nil }}
	mock.StartTLS()
	defer mock.Close()
	host, port, e := net.SplitHostPort(mock.Listener.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	n := NativeNetwork{root: root}
	const bundlePath = "/boot/config/ssl/certs/fixture_unraid_bundle.pem"
	putServiceFixture(t, n, bundlePath, string(old))
	putServiceFixture(t, n, "/proc/sys/kernel/hostname", "fixture\n")
	putServiceFixture(t, n, "/var/local/emhttp/var.ini", "NAME=fixture\nLOCAL_TLD=test\nUSE_SSL=yes\nPORTSSL="+port+"\n")
	putServiceFixture(t, n, "/var/local/emhttp/nginx.ini", "NGINX_LANIP="+host+"\n")
	count := 0
	ignore := false
	n.run = func(ctx context.Context, cmd string, args ...string) (string, error) {
		if cmd != nginxService || !slices.Equal(args, []string{"reload"}) {
			t.Fatal("unexpected service command")
		}
		count++
		if !ignore {
			b, e := os.ReadFile(n.path(bundlePath))
			if e != nil {
				t.Fatal(e)
			}
			reload(b)
		}
		return "", nil
	}
	ctx := WithGrant(t.Context(), tlsAction, []string{"host"})
	before, e := n.CertificateVersion(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e := n.UpdateCertificate(t.Context(), string(next)); e == nil {
		t.Fatal("unauthorized update")
	}
	wrong := syntheticManagementCert(t, "other.test")
	if _, e := n.UpdateCertificate(ctx, string(wrong)); !errors.Is(e, ErrNotApplied) {
		t.Fatal(e)
	}
	if count != 0 {
		t.Fatal("reloaded an invalid certificate")
	}
	ignore = true
	if _, e := n.UpdateCertificate(ctx, string(next)); !errors.Is(e, ErrNotApplied) || count != 2 {
		t.Fatal("expected verified rollback", e, count)
	}
	b, e := os.ReadFile(n.path(bundlePath))
	if e != nil || string(b) != string(old) {
		t.Fatal("original bundle lost")
	}
	ignore = false
	ref, e := n.UpdateCertificate(ctx, string(next))
	if e != nil || !strings.HasPrefix(ref.Ref, "sha256:") || strings.Contains(ref.Ref, "PRIVATE KEY") {
		t.Fatal("incorrect receipt", e)
	}
	if after, e := n.CertificateVersion(ctx); e != nil || after == before {
		t.Fatal("unchanged version", e)
	}
	if _, e := os.Stat(n.path(bundlePath) + ".previous"); !os.IsNotExist(e) {
		t.Fatal("old private key retained after verification")
	}
}
