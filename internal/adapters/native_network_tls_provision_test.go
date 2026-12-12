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
	"fmt"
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

const testProvisionHost = "*.fixture.myunraid.net"

type testProvisionCert struct {
	leaf *x509.Certificate
	pub  string
	pair tls.Certificate
}

func makeProvisionCert(t *testing.T, host string, days int) testProvisionCert {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(int64(days)), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Duration(days) * 24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, e := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	leaf, e := x509.ParseCertificate(der)
	if e != nil {
		t.Fatal(e)
	}
	return testProvisionCert{leaf, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}}
}

type provisionFixture struct {
	NativeNetwork
	t                 *testing.T
	mode, addr, port  string
	current           *testProvisionCert
	fresh             testProvisionCert
	served            atomic.Pointer[tls.Certificate]
	reject, ignore    bool
	requests, reloads int
}

func newProvisionFixture(t *testing.T, mode string) *provisionFixture {
	t.Helper()
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	f := &provisionFixture{NativeNetwork: NativeNetwork{root: root}, t: t, mode: mode, fresh: makeProvisionCert(t, testProvisionHost, 90)}
	fallback := makeProvisionCert(t, "fixture.local", 7)
	f.served.Store(&fallback.pair)
	mock := httptest.NewUnstartedServer(http.NotFoundHandler())
	mock.Config.ErrorLog = log.New(io.Discard, "", 0)
	mock.TLS = &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return f.served.Load(), nil }}
	mock.StartTLS()
	t.Cleanup(mock.Close)
	f.addr, f.port, e = net.SplitHostPort(mock.Listener.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	if e = os.MkdirAll(f.path("/boot/config/ssl/certs"), 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.MkdirAll(f.path("/run"), 0700); e != nil {
		t.Fatal(e)
	}
	putServiceFixture(t, f.NativeNetwork, "/boot/config/Pro.key", "opaque fixture marker")
	putServiceFixture(t, f.NativeNetwork, "/proc/sys/kernel/random/boot_id", "boot-a")
	putServiceFixture(t, f.NativeNetwork, "/var/local/emhttp/var.ini", activeRegistration+"USE_SSL="+mode+"\nPORTSSL="+f.port+"\n")
	putServiceFixture(t, f.NativeNetwork, "/var/local/emhttp/connectStatus.json", `{"connectionStatus":"CONNECTED"}`)
	f.writeINI(false)
	f.run = f.tool
	return f
}
func (f *provisionFixture) writeINI(loaded bool) {
	s := fmt.Sprintf("NGINX_LANIP=%s\nNGINX_PORTSSL=%s\nNGINX_USESSL=%s\n", f.addr, f.port, f.mode)
	if loaded {
		s += "NGINX_CERTPATH=" + provisionBundle + "\nNGINX_LANFQDN=" + strings.ReplaceAll(f.addr, ".", "-") + ".fixture.myunraid.net\nNGINX_CERTNAME=" + testProvisionHost + "\n"
	}
	if f.mode == "auto" && loaded {
		s += "NGINX_DEFAULTURL=https://" + strings.ReplaceAll(f.addr, ".", "-") + ".fixture.myunraid.net:" + f.port + "\n"
	} else {
		s += "NGINX_DEFAULTURL=http://fixture.local\n"
	}
	putServiceFixture(f.t, f.NativeNetwork, "/var/local/emhttp/nginx.ini", s)
}
func (f *provisionFixture) install(c *testProvisionCert) {
	f.current = c
	putServiceFixture(f.t, f.NativeNetwork, provisionBundle, "opaque bundle marker; adapter can only inspect the public leaf via fixed openssl")
}
func (f *provisionFixture) tool(ctx context.Context, path string, args ...string) (string, error) {
	f.t.Helper()
	switch {
	case path == "/usr/bin/php" && slices.Equal(args, []string{"-d", "display_errors=0", "-d", "log_errors=0", "-r", provisionPublicState}):
		raw, e := regular(f.path("/var/local/emhttp/var.ini"))
		if e != nil {
			return "", errTarget
		}
		vars := parseINI(string(raw))[""]
		st, e := os.Stat(f.path("/boot/config/Pro.key"))
		if vars["regCheck"] != "" || vars["regTy"] == "" || vars["regFILE"] != "/boot/config/Pro.key" || e != nil || st.Size() < 1 {
			return "", errTarget
		}
		return fmt.Sprintf(`{"license":%q,"mode":%q,"port":%q}`, hash("synthetic registration"), vars["USE_SSL"], vars["PORTSSL"]), nil
	case path == provisionSSL && slices.Equal(args, []string{"x509", "-in", provisionBundle, "-outform", "PEM"}):
		if f.current == nil {
			return "", errTarget
		}
		return f.current.pub, nil
	case path == provisionSSL && slices.Equal(args, []string{"verify", "-purpose", "sslserver", "-verify_hostname", strings.ReplaceAll(f.addr, ".", "-") + ".fixture.myunraid.net", "-untrusted", provisionBundle, provisionBundle}):
		if f.reject {
			return "", errTarget
		}
		return "OK", nil
	case path == "/usr/bin/php" && slices.Equal(args, []string{"-d", "short_open_tag=1", "-d", "display_errors=0", "-d", "log_errors=0", provisionPHP}):
		f.requests++
		if !f.ignore {
			f.install(&f.fresh)
		}
		return "", nil
	case path == nginxService && slices.Equal(args, []string{"reload"}):
		f.reloads++
		f.served.Store(&f.current.pair)
		f.writeINI(true)
		return "", nil
	default:
		f.t.Fatal("unexpected certificate helper or arguments")
		return "", errTarget
	}
}
func (f *provisionFixture) apply() (Reference, error) {
	return f.ProvisionCertificate(WithGrant(f.t.Context(), tlsProvision, []string{"host"}))
}
func TestNativeNetworkProvisionCertificate(t *testing.T) {
	for _, mode := range []string{"no", "yes", "auto"} {
		t.Run(mode, func(t *testing.T) {
			f := newProvisionFixture(t, mode)
			op := "initial"
			if mode == "auto" {
				old := makeProvisionCert(t, testProvisionHost, 1)
				f.install(&old)
				op = "renew"
			}
			if _, e := f.ProvisionCertificateVersion(t.Context()); e != nil {
				t.Fatal(e)
			}
			ref, e := f.apply()
			if e != nil {
				t.Fatal(e)
			}
			if f.requests != 1 || f.reloads != 1 || ref.Ref != "sha256:"+hash(string(f.fresh.leaf.Raw)) || ref.Values["served"] != "true" || ref.Values["operation"] != op || ref.Values["ssl_mode"] != mode || ref.Values["default_redirect"] != fmt.Sprint(mode == "auto") {
				t.Fatalf("incorrect receipt %v", ref)
			}
			if _, e = f.apply(); !errors.Is(e, ErrNotApplied) || f.requests != 1 {
				t.Fatal("renewed before the 30-day window")
			}
		})
	}
}
func TestNativeNetworkProvisionCertificateGuards(t *testing.T) {
	tests := []struct {
		name string
		edit func(*provisionFixture)
	}{
		{"signed-out", func(f *provisionFixture) {
			putServiceFixture(t, f.NativeNetwork, "/var/local/emhttp/connectStatus.json", `{"connectionStatus":"DISCONNECTED"}`)
		}},
		{"missing-license", func(f *provisionFixture) { os.Remove(f.path("/boot/config/Pro.key")) }},
		{"invalid-license", func(f *provisionFixture) {
			putServiceFixture(t, f.NativeNetwork, "/var/local/emhttp/var.ini", "regCheck=ENOKEYFILE\nregFILE=/boot/config/Pro.key\n")
		}},
		{"custom", func(f *provisionFixture) { c := makeProvisionCert(t, "custom.example", 2); f.install(&c) }},
		{"early", func(f *provisionFixture) { c := makeProvisionCert(t, testProvisionHost, 45); f.install(&c) }},
		{"foreign-target", func(f *provisionFixture) { f.addr = "198.51.100.52"; f.writeINI(false) }},
		{"pending", func(f *provisionFixture) {
			putServiceFixture(t, f.NativeNetwork, provisionBundle+".new", "existing work")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newProvisionFixture(t, "yes")
			tc.edit(f)
			if _, e := f.apply(); !errors.Is(e, ErrNotApplied) || f.requests > 0 || f.reloads > 0 {
				t.Fatal("attempted a provision outside eligible state")
			}
		})
	}
	f := newProvisionFixture(t, "yes")
	if _, e := f.ProvisionCertificate(WithGrant(t.Context(), tlsAction, []string{"host"})); e == nil || f.requests > 0 {
		t.Fatal("upload grant authorized issuance")
	}
	f.ignore = true
	if _, e := f.apply(); e == nil || errors.Is(e, ErrNotApplied) || f.reloads > 0 {
		t.Fatal("accepted an absent certificate after the request")
	}
	f.ignore = false
	f.reject = true
	if _, e := f.apply(); e == nil || errors.Is(e, ErrNotApplied) || f.reloads > 0 {
		t.Fatal("loaded an untrusted certificate")
	}
}
